package identity

import (
	"encoding/hex"
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// NativeBatchService is deliberately distinct from Agent Runtime and
// SandboxProvider. Only a dedicated CCP operator credential may submit
// native platform tasks. This grant cannot stand in for Agent authorization.
const NativeBatchService = "compute-control-panel"
const NativeBatchResourceType = "batch-task"

var nativeOperatorAccount = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

var ErrNativeBatchDenied = errors.New("native batch authority denied")

// NativeBatchGrant is immutable, trusted operator configuration, not a
// request DTO. One scope binds the native operator to one registered class.
type NativeBatchGrant struct {
	Subject, TenantID, ProjectID, ProviderID, PoolID, CapabilityDigest string
}

func (g NativeBatchGrant) Validate() error {
	for _, v := range []string{g.Subject, g.TenantID, g.ProjectID, g.ProviderID, g.PoolID, g.CapabilityDigest} {
		if v == "" || len(v) > 512 || strings.ContainsAny(v, "*?") {
			return ErrNativeBatchDenied
		}
		for _, b := range []byte(v) {
			if b < 0x21 || b > 0x7e {
				return ErrNativeBatchDenied
			}
		}
	}
	u, err := url.Parse(g.Subject)
	if err != nil || u.Scheme != "spiffe" || u.Host == "" || u.Host != strings.ToLower(u.Host) || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || u.Opaque != "" || u.String() != g.Subject || !strings.HasPrefix(u.Path, "/") {
		return ErrNativeBatchDenied
	}
	// The v0.1 native credential is isolated in the CCP namespace.
	// Even an explicitly supplied Runtime/Agent ServiceAccount cannot
	// become a native operator by changing the owner selector.
	account, ok := strings.CutPrefix(u.Path, "/ns/compute-control-panel/sa/")
	if !ok || len(account) > 63 || !nativeOperatorAccount.MatchString(account) || u.Port() != "" {
		return ErrNativeBatchDenied
	}
	d := strings.TrimPrefix(g.CapabilityDigest, "sha256:")
	if len(d) != 64 || d != strings.ToLower(d) || g.CapabilityDigest != "sha256:"+d {
		return ErrNativeBatchDenied
	}
	if _, err := hex.DecodeString(d); err != nil {
		return ErrNativeBatchDenied
	}
	return nil
}

func (g NativeBatchGrant) Allows(p WorkloadPrincipal, project, service, resourceType string) bool {
	if g.Validate() != nil || p.Subject != g.Subject || p.TenantID != g.TenantID ||
		p.Service != NativeBatchService || project != g.ProjectID || service != NativeBatchService || resourceType != NativeBatchResourceType {
		return false
	}
	for _, v := range p.ProjectIDs {
		if v == project {
			return true
		}
	}
	return false
}

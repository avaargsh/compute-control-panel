package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

const hostInventoryReadPath = "/api/v1/host-inventory"

// HostInventoryBindingHeader is a service-only consistency check carried over
// authenticated mTLS. It is not a signature, grant, secret or proof of capacity.
const HostInventoryBindingHeader = "X-CCP-Host-Inventory-Binding"

// HostInventoryBindingDigest canonicalizes the trusted deployment binding and
// authorized cluster scope. Both producer and consumer must independently
// select the expected binding; never derive it from a caller-supplied header.
func HostInventoryBindingDigest(b pd.InventoryPoolBinding, clusterScope string) (string, error) {
	if !b.Valid() || clusterScope == "" || len(clusterScope) > 256 ||
		strings.TrimSpace(clusterScope) != clusterScope || !utf8.ValidString(clusterScope) ||
		strings.ContainsRune(clusterScope, utf8.RuneError) {
		return "", errors.New("invalid host inventory binding")
	}
	canonical, err := json.Marshal([]string{"ccp.host-inventory.binding/v1",
		b.Scope.Tenant, b.Scope.Project, b.Scope.Pool, b.ProviderID, b.ClusterUID,
		clusterScope, b.Scope.Model, b.Scope.GPU, b.Scope.Shape, b.Scope.Fabric})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(canonical)
	return hex.EncodeToString(digest[:]), nil
}

type HostInventoryReadDependencies struct {
	Authenticator WorkloadAuthenticator
	Authorizer    ComputePoolReadAuthorizer
	Binding       pd.InventoryPoolBinding
	Resolve       func(context.Context, pd.PoolGrantSnapshot) (pd.InventoryPoolHostAuthority, error)
	Now           func() time.Time
	MaxWindow     time.Duration
}

type hostInventoryResponse struct {
	Kind                string                               `json:"kind"`
	Items               []hostidentity.HostInventoryEvidence `json:"items"`
	ExpiresAt           time.Time                            `json:"expires_at"`
	PhysicalGPUVerified bool                                 `json:"physical_gpu_verified"`
}

// NewHostInventoryReadHandler is unmounted and requires a trusted service
// authenticator (verified SPIFFE), restricted Pool grant/Host readers, fixed
// deployment binding and an authoritative clock. It is not a browser login
// bridge, cluster-wide inventory or physical GPU capacity authority.
func NewHostInventoryReadHandler(d HostInventoryReadDependencies) (http.Handler, error) {
	if missingProviderManagementDependency(d.Authenticator) || missingProviderManagementDependency(d.Authorizer) || !d.Binding.Valid() || d.Resolve == nil || d.Now == nil || d.MaxWindow <= 0 || d.MaxWindow > 30*time.Second {
		return nil, errors.New("host inventory read requires fixed scope, service authorization, sources and clock")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.URL.Path != hostInventoryReadPath || r.URL.EscapedPath() != hostInventoryReadPath {
			writeWorkloadAPIError(w, 404, "NOT_FOUND", "The endpoint was not found")
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeWorkloadAPIError(w, 405, "METHOD_NOT_ALLOWED", "Only GET is supported")
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			writeWorkloadAPIError(w, 400, "INVALID_QUERY", "Query parameters are not supported")
			return
		}
		var initial, final pd.PoolGrantSnapshot
		authFailure := 0
		readGrant := func(ctx context.Context, b pd.InventoryPoolBinding) (pd.PoolGrantSnapshot, error) {
			p, err := d.Authenticator.Authenticate(ctx, r.WithContext(ctx))
			if err != nil || !validWorkloadPrincipal(p) || !strings.HasPrefix(p.Subject, "spiffe://") {
				authFailure = 401
				return pd.PoolGrantSnapshot{}, pd.ErrUnproven
			}
			if b != d.Binding || p.TenantID != b.Scope.Tenant || !projectAllowed(p, b.Scope.Project) {
				authFailure = 403
				return pd.PoolGrantSnapshot{}, pd.ErrUnproven
			}
			grant, err := d.Authorizer.Read(ctx, p, b)
			if err != nil || !grant.ValidFor(b) || grant.Subject != p.Subject || grant.Service != p.Service {
				authFailure = 403
				return pd.PoolGrantSnapshot{}, pd.ErrUnproven
			}
			if initial.ObservedAt.IsZero() {
				initial = grant
			} else if !initial.SameGrant(grant) {
				authFailure = 403
				return pd.PoolGrantSnapshot{}, pd.ErrUnproven
			}
			final = grant
			return grant, nil
		}
		items, err := pd.ReadPoolHostInventory(r.Context(), d.Binding, readGrant, d.Resolve, d.MaxWindow)
		if authFailure == 401 {
			writeWorkloadAPIError(w, 401, "UNAUTHENTICATED", "A valid service identity is required")
			return
		}
		if authFailure == 403 {
			writeWorkloadAPIError(w, 403, "HOST_INVENTORY_READ_DENIED", "Host inventory access is denied")
			return
		}
		deadline := initial.ExpiresAt
		if bound := initial.ObservedAt.Add(d.MaxWindow); bound.Before(deadline) {
			deadline = bound
		}
		for _, item := range items {
			if item.ExpiresAt.Before(deadline) {
				deadline = item.ExpiresAt
			}
		}
		now := d.Now()
		if err != nil || items == nil || r.Context().Err() != nil || now.IsZero() || now.Before(final.ObservedAt) || !now.Before(deadline) {
			writeWorkloadAPIError(w, 502, "HOST_INVENTORY_SOURCE_FAILED", "The host inventory source cannot be verified")
			return
		}
		bindingDigest, err := HostInventoryBindingDigest(d.Binding, final.ClusterScope)
		if err != nil {
			writeWorkloadAPIError(w, 502, "HOST_INVENTORY_SOURCE_FAILED", "The host inventory source cannot be verified")
			return
		}
		w.Header().Set(HostInventoryBindingHeader, bindingDigest)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(hostInventoryResponse{Kind: "AUTHORIZED_HOST_LIVENESS_EVIDENCE", Items: items, ExpiresAt: deadline.UTC()})
	}), nil
}

//go:build linux

package consoleauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/httpapi"
	"golang.org/x/sys/unix"
)

var errHostInventoryUserGrant = errors.New("host inventory user grant unavailable")

const maxHostInventoryUserGrantBytes = 64 << 10

type hostInventoryUserGrantDocument struct {
	Kind  string               `json:"kind"`
	Grant pd.PoolGrantSnapshot `json:"grant"`
}

// A deployment-controlled read-only user grant snapshot, never a grant issuer.
// Require a separate publisher UID and dedicated read-only group (0640).
// Parent directories, ACLs, mount permissions and dropped Linux capabilities
// must be independently verified; the Console must not be able to write or
// replace the publisher directory or file.
// A separate authority publishes canonical short-lived snapshots by atomic
// rename and removes them on revocation. No cache, SPIFFE substitution, or
// renewal of the issuer's observation time. This remains unmounted.
type hostInventoryUserGrantFile struct {
	path         string
	publisherUID uint32
	readerGID    uint32
	binding      pd.InventoryPoolBinding
	clusterScope string
	now          func() time.Time
}

func newHostInventoryUserGrantFile(path string, publisherUID, readerGID uint32, binding pd.InventoryPoolBinding, clusterScope string, now func() time.Time) (*hostInventoryUserGrantFile, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || now == nil {
		return nil, errHostInventoryUserGrant
	}
	if _, err := pd.HostInventoryBindingDigest(binding, clusterScope); err != nil {
		return nil, errHostInventoryUserGrant
	}
	groups, err := os.Getgroups()
	if err != nil || !hostInventoryGrantReaderAllowed(uint32(os.Geteuid()), publisherUID, readerGID, append(groups, os.Getegid())) {
		return nil, errHostInventoryUserGrant
	}
	return &hostInventoryUserGrantFile{path: path, publisherUID: publisherUID, readerGID: readerGID, binding: binding, clusterScope: clusterScope, now: now}, nil
}

func (s *hostInventoryUserGrantFile) read(ctx context.Context, principal httpapi.WorkloadPrincipal, binding pd.InventoryPoolBinding) (pd.PoolGrantSnapshot, error) {
	deny := func() (pd.PoolGrantSnapshot, error) { return pd.PoolGrantSnapshot{}, errHostInventoryUserGrant }
	if s == nil || ctx == nil || ctx.Err() != nil || binding != s.binding || principal.TenantID != binding.Scope.Tenant ||
		principal.Service != "console" || !strings.HasPrefix(principal.Subject, "ccp-console-admin:") ||
		len(principal.Subject) <= len("ccp-console-admin:") || len(principal.ProjectIDs) != 1 || principal.ProjectIDs[0] != binding.Scope.Project {
		return deny()
	}
	fd, err := unix.Open(s.path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return deny()
	}
	f := os.NewFile(uintptr(fd), s.path)
	defer f.Close()
	validFile := func(info os.FileInfo) bool {
		return hostInventoryGrantFilePermissions(info, s.publisherUID, s.readerGID)
	}
	before, err := f.Stat()
	if err != nil || !validFile(before) {
		return deny()
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxHostInventoryUserGrantBytes+1))
	if err != nil || int64(len(raw)) != before.Size() || ctx.Err() != nil {
		return deny()
	}
	after, err := f.Stat()
	if err != nil || !validFile(after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return deny()
	}
	// Observe replacement/removal during the read; the outer handler still
	// rereads the independent grant after fetching evidence.
	current, err := os.Lstat(s.path)
	if err != nil || !validFile(current) || !os.SameFile(after, current) {
		return deny()
	}
	raw = bytes.TrimSuffix(raw, []byte("\n"))
	var doc hostInventoryUserGrantDocument
	if json.Unmarshal(raw, &doc) != nil || doc.Kind != "CCP_HOST_INVENTORY_USER_GRANT_V1" {
		return deny()
	}
	canonical, err := json.Marshal(doc)
	if err != nil || !bytes.Equal(raw, canonical) {
		return deny()
	}
	g, now := doc.Grant, s.now()
	if now.IsZero() || ctx.Err() != nil || !g.ValidFor(binding) || g.Subject != principal.Subject ||
		g.Service != principal.Service || g.ClusterScope != s.clusterScope || now.Before(g.ObservedAt) ||
		!now.Before(g.ExpiresAt) || g.ExpiresAt.After(g.ObservedAt.Add(30*time.Second)) {
		return deny()
	}
	return g, nil
}

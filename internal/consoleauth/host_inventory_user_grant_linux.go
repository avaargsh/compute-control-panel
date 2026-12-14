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
	"syscall"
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
// The publisher UID, dedicated read-only GID and all parent directories must
// be independently trusted. Deploy with distinct non-root Console UID, no
// write access to the publisher directory/file, and group read only (0640).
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
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || now == nil ||
		!hostInventoryGrantReaderProcessAllowed(publisherUID, readerGID) {
		return nil, errHostInventoryUserGrant
	}
	if _, err := pd.HostInventoryBindingDigest(binding, clusterScope); err != nil {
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
	// Reject symlinks anywhere in the configured path, not only the leaf.
	// No fallback on kernels without openat2: fail closed.
	open := func(flags uint64) (int, error) {
		return unix.Openat2(unix.AT_FDCWD, s.path, &unix.OpenHow{Flags: flags, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS})
	}
	fd, err := open(unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NONBLOCK)
	if err != nil {
		return deny()
	}
	f := os.NewFile(uintptr(fd), s.path)
	defer f.Close()
	validFile := func(info os.FileInfo) bool {
		st, ok := info.Sys().(*syscall.Stat_t)
		return ok && st.Uid == s.publisherUID && st.Gid == s.readerGID && st.Nlink == 1 && info.Mode().IsRegular() &&
			info.Mode().Perm() == 0640 && info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) == 0 &&
			info.Size() > 0 && info.Size() <= maxHostInventoryUserGrantBytes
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
	currentFD, err := open(unix.O_PATH | unix.O_CLOEXEC)
	if err != nil {
		return deny()
	}
	currentFile := os.NewFile(uintptr(currentFD), s.path)
	defer currentFile.Close()
	current, err := currentFile.Stat()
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

package pd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// PoolEvidenceFile is a Linux local, fixed-scope snapshot input. The parent
// directory must be deployment-controlled and not writable by untrusted users.
// Publishers replace the whole file atomically. No evidence-provided path,
// signer key or authority is accepted; the caller still verifies signatures,
// freshness and the independently resolved authority around every read.
type PoolEvidenceFile struct {
	path    string
	binding InventoryPoolBinding
}

const maxPoolEvidenceFileBytes = 8 * 1024 * 1024

func NewPoolEvidenceFile(path string, binding InventoryPoolBinding) (*PoolEvidenceFile, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !binding.Valid() {
		return nil, ErrUnproven
	}
	return &PoolEvidenceFile{path: path, binding: binding}, nil
}

// Read implements the existing inventory evidence callback. A fresh open on
// every request observes atomic publication without a stale-cache fallback.
func (s *PoolEvidenceFile) Read(ctx context.Context, fence InventoryRevisionFence) (InventoryPoolEvidence, error) {
	fail := func() (InventoryPoolEvidence, error) { return InventoryPoolEvidence{}, ErrUnproven }
	if s == nil || ctx == nil || ctx.Err() != nil || fence.Scope != s.binding.Scope ||
		fence.ProviderID != s.binding.ProviderID || fence.ClusterUID != s.binding.ClusterUID ||
		fence.PoolRevision == 0 || fence.TopologyRevision == 0 {
		return fail()
	}
	// NOFOLLOW protects the leaf; NONBLOCK prevents a FIFO from blocking
	// before its type is checked. Trusted parent directories are mandatory.
	fd, err := unix.Open(s.path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return fail()
	}
	f := os.NewFile(uintptr(fd), s.path)
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Size() <= 0 || before.Size() > maxPoolEvidenceFileBytes {
		return fail()
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxPoolEvidenceFileBytes+1))
	if err != nil || len(raw) > maxPoolEvidenceFileBytes || int64(len(raw)) != before.Size() || ctx.Err() != nil {
		return fail()
	}
	after, err := f.Stat()
	if err != nil || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return fail()
	}
	return decodePoolEvidenceFile(raw, fence)
}

// The v1 transport is exactly json.Marshal(InventoryPoolEvidence), with an
// optional final LF. Re-encoding rejects unknown/missing/duplicate keys,
// case-insensitive aliases and noncanonical representations. This is NOT
// a new signing format. The existing signed payloads remain unchanged.
func decodePoolEvidenceFile(raw []byte, fence InventoryRevisionFence) (InventoryPoolEvidence, error) {
	fail := func() (InventoryPoolEvidence, error) { return InventoryPoolEvidence{}, ErrUnproven }
	if len(raw) == 0 || len(raw) > maxPoolEvidenceFileBytes {
		return fail()
	}
	raw = bytes.TrimSuffix(raw, []byte("\n"))
	var e InventoryPoolEvidence
	if err := json.Unmarshal(raw, &e); err != nil {
		return fail()
	}
	canonical, err := json.Marshal(e)
	if err != nil || !bytes.Equal(raw, canonical) || !e.Inventory.Complete || !e.Aliases.Complete ||
		len(e.Inventory.Devices) == 0 || len(e.Inventory.Devices) > 65536 ||
		len(e.Inventory.Devices) != len(e.DeviceStates) || len(e.Inventory.Devices) != len(e.Aliases.Aliases) {
		return fail()
	}
	matches := func(m SourceMeta) bool {
		return m.Scope == fence.Scope && m.ProviderID == fence.ProviderID && m.ClusterUID == fence.ClusterUID &&
			m.PoolRevision == fence.PoolRevision && m.TopologyRevision == fence.TopologyRevision
	}
	if !matches(e.Inventory.Source) || !matches(e.Aliases.Source) {
		return fail()
	}
	for _, state := range e.DeviceStates {
		if !matches(state.Health.Source) || !matches(state.Occupancy.Source) {
			return fail()
		}
	}
	return e, nil
}

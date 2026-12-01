package pd_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/pdtest"
	"golang.org/x/sys/unix"
)

func TestPoolEvidenceFileLinux(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	binding := pd.InventoryPoolBinding{
		Scope:      pd.Scope{Tenant: "tenant-a", Project: "project-a", Pool: "pool-a", Model: "model-a", GPU: "gpu-a", Shape: "shape-a", Fabric: "fabric-a"},
		ProviderID: "provider-a", ClusterUID: "cluster-a",
	}
	a, e := pdtest.SignedPool(t, now.Add(-time.Second), binding, "node-a")
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "snapshot.json")
	source, err := pd.NewPoolEvidenceFile(path, binding)
	if err != nil {
		t.Fatal(err)
	}
	write := func(data []byte) {
		t.Helper()
		tmp := path + ".new"
		if err := os.WriteFile(tmp, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
	}
	deny := func(f pd.InventoryRevisionFence) {
		t.Helper()
		if _, err := source.Read(ctx, f); err == nil {
			t.Fatal("unproven evidence file accepted")
		}
	}
	deny(a.Fence)
	write(append(bytes.Clone(raw), '\n'))
	got, err := source.Read(ctx, a.Fence)
	if err != nil {
		t.Fatal(err)
	}
	view, err := pd.VerifyInventoryPoolView(now, got, a.Policies, a.Fence, nil)
	if err != nil || view.DeclaredDevices != 1 || view.Coverage.DeclaredFreeWithoutCoverage != 1 || view.Coverage.PhysicalCapacityVerified {
		t.Fatalf("signed file verification: %+v err=%v", view, err)
	}
	foreign := a.Fence
	foreign.Scope.Project = "foreign"
	deny(foreign)
	stale := a.Fence
	stale.PoolRevision++
	deny(stale)
	write(append(bytes.Clone(raw), []byte("{}")...))
	deny(a.Fence)
	write(bytes.Replace(raw, []byte(`"Complete":true`), []byte(`"Complete":true,"Complete":true`), 1))
	deny(a.Fence)
	write(bytes.Replace(raw, []byte(`"Complete":true`), []byte(`"complete":true`), 1))
	deny(a.Fence)
	write(append([]byte(`{"Unknown":true,`), raw[1:]...))
	deny(a.Fence)
	write(bytes.Repeat([]byte("x"), 8*1024*1024+1))
	deny(a.Fence)
	// A well-formed altered signature is not rejected by the transport,
	// but the existing independent verifier must reject it.
	e.InventorySignature[0] ^= 1
	tampered, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	write(tampered)
	got, err = source.Read(ctx, a.Fence)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pd.VerifyInventoryPoolView(now, got, a.Policies, a.Fence, nil); err == nil {
		t.Fatal("tampered signed evidence accepted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	target := path + ".target"
	if err := os.WriteFile(target, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	deny(a.Fence)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	deny(a.Fence)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	write(raw)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := source.Read(canceled, a.Fence); err == nil {
		t.Fatal("canceled read accepted")
	}
	if _, err := pd.NewPoolEvidenceFile("relative.json", binding); err == nil {
		t.Fatal("relative path accepted")
	}
}

package pd

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestHostInventoryBindingDigest(t *testing.T) {
	b := InventoryPoolBinding{Scope: Scope{Tenant: "tenant-a", Project: "project-a", Pool: "pool-a", Model: "model-a", GPU: "gpu-a", Shape: "shape-a", Fabric: "fabric-a"}, ProviderID: "provider-a", ClusterUID: "cluster-uid-a"}
	const cluster = "cluster-a"
	want := sha256.Sum256([]byte(`["ccp.host-inventory.binding/v1","tenant-a","project-a","pool-a","provider-a","cluster-uid-a","cluster-a","model-a","gpu-a","shape-a","fabric-a"]`))
	digest, err := HostInventoryBindingDigest(b, cluster)
	if err != nil || digest != hex.EncodeToString(want[:]) {
		t.Fatalf("canonical digest=%q err=%v", digest, err)
	}
	for i := 0; i < 10; i++ {
		other, scope := b, cluster
		fields := []*string{&other.Scope.Tenant, &other.Scope.Project, &other.Scope.Pool, &other.ProviderID, &other.ClusterUID, &scope, &other.Scope.Model, &other.Scope.GPU, &other.Scope.Shape, &other.Scope.Fabric}
		*fields[i] += "-other"
		got, err := HostInventoryBindingDigest(other, scope)
		if err != nil || got == digest || len(got) != 64 {
			t.Fatalf("field %d not bound", i)
		}
		*fields[i] = ""
		if got, err := HostInventoryBindingDigest(other, scope); err == nil || got != "" {
			t.Fatalf("empty field %d accepted", i)
		}
	}
	if got, err := HostInventoryBindingDigest(b, " cluster-a"); err == nil || got != "" {
		t.Fatal("invalid cluster scope accepted")
	}
}

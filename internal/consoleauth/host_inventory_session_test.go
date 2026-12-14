package consoleauth

import (
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
)

func TestHostInventorySessionMetadata(t *testing.T) {
	b := pd.InventoryPoolBinding{
		Scope: pd.Scope{Tenant: "tenant-a", Project: "project-a", Pool: "pool-a", Model: "model-a", GPU: "gpu-a", Shape: "shape-a", Fabric: "fabric-a"},
		ProviderID: "provider-a", ClusterUID: "uid-a",
	}
	m := &Manager{hostInventoryScope: newHostInventorySessionScope(b, "cluster-a")}
	a := m.hostInventorySessionMetadata(storedSession{csrf: "session-a"})
	bb := m.hostInventorySessionMetadata(storedSession{csrf: "session-b"})
	if a == nil || bb == nil || a.Marker == "" || a.Marker == bb.Marker || a.Marker == "session-a" {
		t.Fatal("missing independent presentation marker")
	}
	if a.TenantID != "tenant-a" || a.ProjectID != "project-a" || a.PoolID != "pool-a" ||
		a.ProviderID != "provider-a" || a.ClusterUID != "uid-a" || a.ClusterScope != "cluster-a" ||
		a.ModelID != "model-a" || a.GPUID != "gpu-a" || a.ShapeID != "shape-a" || a.FabricID != "fabric-a" {
		t.Fatal("incomplete fixed scope")
	}
	if again := m.hostInventorySessionMetadata(storedSession{csrf: "session-a"}); *again != *a {
		t.Fatal("unstable session marker")
	}
	if (&Manager{}).hostInventorySessionMetadata(storedSession{csrf: "session-a"}) != nil ||
		m.hostInventorySessionMetadata(storedSession{}) != nil {
		t.Fatal("metadata must be absent without scope or session")
	}
}

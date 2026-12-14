package consoleauth

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestHostInventorySessionScopeJSON(t *testing.T) {
	scope := &hostInventorySessionScope{
		TenantID: "tenant-a", ProjectID: "project-a", PoolID: "pool-a", ProviderID: "provider-a",
		ClusterScope: "cluster-a", ClusterUID: "uid-a", ModelID: "model-a", GPUID: "gpu-a", ShapeID: "shape-a", FabricID: "fabric-a",
	}
	for _, tc := range []struct {
		name  string
		scope *hostInventorySessionScope
		want  map[string]any
	}{
		{"disabled", nil, map[string]any{"authenticated": true, "project_id": "project-a", "csrf_token": "fixture"}},
		{"enabled", scope, map[string]any{"authenticated": true, "project_id": "project-a", "csrf_token": "fixture", "host_inventory_scope": map[string]any{
			"tenant_id": "tenant-a", "project_id": "project-a", "pool_id": "pool-a", "provider_id": "provider-a", "cluster_scope": "cluster-a", "cluster_uid": "uid-a", "model_id": "model-a", "gpu_id": "gpu-a", "shape_id": "shape-a", "fabric_id": "fabric-a",
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(consoleSessionResponse{Authenticated: true, ProjectID: "project-a", CSRFToken: "fixture", HostInventoryScope: tc.scope})
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("unexpected session projection: %s", body)
			}
		})
	}
}

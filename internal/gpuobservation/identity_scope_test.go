package gpuobservation

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// A scoped observation must remain usable on a multi-tenant node without
// exposing other namespaces or interpreting omitted assignments as free.
func TestCollectScopedIdentityMixedNamespaces(t *testing.T) {
	for _, tc := range []struct {
		name         string
		own          bool
		missing      bool
		foreignClaim bool
	}{
		{"mixed", true, false, false}, {"foreign only", false, false, false}, {"unknown own pod", true, true, false}, {"foreign claim", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(_ context.Context, path string, out any) error {
				switch path {
				case "/api/v1/nodes/node":
					return json.Unmarshal([]byte(`{"apiVersion":"v1","kind":"Node","metadata":{"name":"node","uid":"node-uid","resourceVersion":"n/1"}}`), out)
				default:
					if tc.missing {
						return json.Unmarshal([]byte(`{"apiVersion":"v1","kind":"PodList","metadata":{"resourceVersion":"l/1"},"items":[]}`), out)
					}
					return json.Unmarshal([]byte(`{"apiVersion":"v1","kind":"PodList","metadata":{"resourceVersion":"l/1"},"items":[{"metadata":{"namespace":"ns","name":"p","uid":"p-uid","resourceVersion":"p/1"},"spec":{"nodeName":"node"}}]}`), out)
				}
			}
			list := listFunc(func(context.Context) (*PodResourcesResponse, error) {
				pod := func(ns, id string) PodResources {
					return PodResources{Namespace: ns, Name: "p", Containers: []ContainerResources{{Name: "worker", Devices: []PluginDeviceGroup{{ResourceName: "nvidia.com/gpu", DeviceIDs: []string{id}}}, Claims: []ClaimReference{{Namespace: ns, Name: "claim"}}}}}
				}
				pods := []PodResources{pod("foreign", "foreign-secret")}
				if tc.own {
					own := pod("ns", "local-id")
					if tc.foreignClaim {
						own.Containers[0].Claims[0].Namespace = "foreign"
					}
					pods = append(pods, own)
				}
				return &PodResourcesResponse{Pods: pods}, nil
			})
			got, err := CollectScopedIdentity(context.Background(), read, list, "node", "node-uid", "ns", 5*time.Second)
			if tc.missing || tc.foreignClaim {
				if err == nil || len(got.Snapshot.PluginAssignments) != 0 || len(got.Snapshot.ClaimReferences) != 0 || len(got.Pods) != 0 {
					t.Fatalf("partial result: %+v %v", got, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Namespace != "ns" || got.NodeUID != "node-uid" {
				t.Fatalf("missing scope: %+v", got)
			}
			want := 0
			if tc.own {
				want = 1
			}
			if len(got.Snapshot.PluginAssignments) != want || len(got.Snapshot.ClaimReferences) != want || len(got.Pods) != want {
				t.Fatalf("scope leaked or dropped: %+v", got)
			}
			if tc.own && (got.Snapshot.PluginAssignments[0].DeviceID != "local-id" || got.Snapshot.ClaimReferences[0].ClaimNamespace != "ns" || got.Pods[0].UID != "p-uid") {
				t.Fatalf("bad local observation: %+v", got)
			}
		})
	}
}

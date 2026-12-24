package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func TestKueueQueueRouteCandidatePinnedTLS(t *testing.T) {
	pin := KueueQueueRoutePin{
		ClusterNamespaceUID: "cluster-anchor", Namespace: "tenant-a", NamespaceUID: "tenant-uid",
		LocalQueueName: "local-a", LocalQueueUID: "local-uid", ClusterQueueName: "cluster-a", ClusterQueueUID: "queue-uid", FlavorName: "flavor-a", FlavorUID: "flavor-uid",
	}
	type observer func(context.Context, KueueQueueRoutePin) (KueueQueueRouteObservation, error)
	for _, version := range []string{KueueAPIV1Beta1, KueueAPIV1Beta2} {
		t.Run(version, func(t *testing.T) {
			for _, scenario := range []string{"exact_rotation", "wrong_cluster_anchor", "namespace_replaced", "namespace_terminating",
				"local_replaced", "cluster_replaced", "wrong_route", "wrong_kind", "wrong_api_version", "queue_deleting",
				"missing_resource_version", "changed_second_sweep", "anchor_changed_second_sweep", "forbidden",
				"not_found", "redirect", "wrong_token", "invalid_pin", "canceled", "flavor_replaced", "wrong_flavor", "multiple_flavors", "multiple_groups", "flavor_drift", "flavor_placement_drift", "flavor_deleting", "no_resource_groups"} {
				t.Run(scenario, func(t *testing.T) {
					var reads, redirects atomic.Int32
					var token atomic.Value
					token.Store("test-token-a")
					target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						redirects.Add(1)
						http.Error(w, "unexpected target", http.StatusForbidden)
					}))
					defer target.Close()
					apiVersion := "kueue.x-k8s.io/" + version
					srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						n := reads.Add(1)
						if r.Method != "GET" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer "+token.Load().(string) {
							http.Error(w, "denied", http.StatusForbidden)
							return
						}
						if scenario == "forbidden" {
							http.Error(w, "denied route", http.StatusForbidden)
							return
						}
						if scenario == "not_found" {
							http.NotFound(w, r)
							return
						}
						if scenario == "redirect" {
							http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
							return
						}
						meta := map[string]any{"resourceVersion": "opaque-a"}
						obj := map[string]any{"metadata": meta}
						switch r.URL.Path {
						case "/api/v1/namespaces/kube-system":
							obj["apiVersion"], obj["kind"] = "v1", "Namespace"
							meta["name"], meta["uid"] = "kube-system", "cluster-anchor"
							obj["status"] = map[string]string{"phase": "Active"}
							if scenario == "wrong_cluster_anchor" || (scenario == "anchor_changed_second_sweep" && n > 5) {
								meta["uid"] = "other-anchor"
							}
						case "/api/v1/namespaces/tenant-a":
							obj["apiVersion"], obj["kind"] = "v1", "Namespace"
							meta["name"], meta["uid"] = "tenant-a", "tenant-uid"
							obj["status"] = map[string]string{"phase": "Active"}
							if scenario == "namespace_replaced" {
								meta["uid"] = "different-namespace-uid"
							}
							if scenario == "namespace_terminating" {
								obj["status"] = map[string]string{"phase": "Terminating"}
							}
						case "/apis/" + apiVersion + "/namespaces/tenant-a/localqueues/local-a":
							obj["apiVersion"], obj["kind"] = apiVersion, "LocalQueue"
							meta["namespace"], meta["name"], meta["uid"] = "tenant-a", "local-a", "local-uid"
							obj["spec"] = map[string]string{"clusterQueue": "cluster-a"}
							if scenario == "local_replaced" {
								meta["uid"] = "different-local-uid"
							}
							if scenario == "wrong_route" {
								obj["spec"] = map[string]string{"clusterQueue": "another-cluster-queue"}
							}
							if scenario == "wrong_kind" {
								obj["kind"] = "Workload"
							}
							if scenario == "wrong_api_version" {
								obj["apiVersion"] = "kueue.x-k8s.io/v1alpha1"
							}
							if scenario == "queue_deleting" {
								meta["deletionTimestamp"] = "2026-12-22T12:00:00Z"
							}
							if scenario == "missing_resource_version" {
								delete(meta, "resourceVersion")
							}
							if scenario == "changed_second_sweep" && n > 5 {
								meta["resourceVersion"] = "opaque-b"
							}
						case "/apis/" + apiVersion + "/clusterqueues/cluster-a":
							obj["apiVersion"], obj["kind"] = apiVersion, "ClusterQueue"
							meta["name"], meta["uid"] = "cluster-a", "queue-uid"
							flavors := []any{map[string]string{"name": "flavor-a"}}
							if scenario == "wrong_flavor" {
								flavors = []any{map[string]string{"name": "foreign"}}
							}
							if scenario == "multiple_flavors" {
								flavors = append(flavors, map[string]string{"name": "foreign"})
							}
							groups := []any{map[string]any{"coveredResources": []string{"cpu", "memory"}, "flavors": flavors}}
							if scenario == "multiple_groups" {
								groups = append(groups, map[string]any{"coveredResources": []string{"pods"}, "flavors": []any{map[string]string{"name": "foreign"}}})
							}
							if scenario == "no_resource_groups" {
								groups = nil
							}
							obj["spec"] = map[string]any{"resourceGroups": groups}
							if scenario == "cluster_replaced" {
								meta["uid"] = "different-cluster-uid"
							}
						case "/apis/" + apiVersion + "/resourceflavors/flavor-a":
							obj["apiVersion"], obj["kind"] = apiVersion, "ResourceFlavor"
							meta["name"], meta["uid"] = "flavor-a", "flavor-uid"
							obj["spec"] = map[string]any{"nodeLabels": map[string]string{"gpu-model": "A100"}}
							if scenario == "flavor_placement_drift" && n > 5 {
								obj["spec"] = map[string]any{"nodeLabels": map[string]string{"gpu-model": "H100"}}
							}

							if scenario == "flavor_replaced" {
								meta["uid"] = "foreign-uid"
							}
							if scenario == "flavor_drift" && n > 5 {
								meta["resourceVersion"] = "opaque-b"
							}
							if scenario == "flavor_deleting" {
								meta["deletionTimestamp"] = "2026-12-22T12:00:00Z"
							}

						default:
							t.Errorf("unexpected path %q (no Job, list or mutating endpoint permitted)", r.URL.Path)
							http.NotFound(w, r)
							return
						}
						w.Header().Set("Content-Type", "application/json")
						if err := json.NewEncoder(w).Encode(obj); err != nil {
							t.Errorf("write fixture: %v", err)
						}
					}))
					defer srv.Close()
					ca, path := serviceAccountTestFiles(t, srv)
					var observe observer
					if version == KueueAPIV1Beta1 {
						r, err := NewServiceAccountKubernetesObservationReader(srv.URL, ca, path)
						if err != nil {
							t.Fatal(err)
						}
						observe = r.ObserveQueueRouteCandidate
					} else {
						r, err := NewServiceAccountKueueV1Beta2QueueCandidate(srv.URL, ca, path)
						if err != nil {
							t.Fatal(err)
						}
						observe = r.ReadRouteCandidate
					}
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					input := pin
					if scenario == "invalid_pin" {
						input.Namespace = "../other"
					}
					if scenario == "canceled" {
						cancel()
					}
					if scenario == "wrong_token" {
						if err := os.WriteFile(path, []byte("wrong-fixture-token"), 0600); err != nil {
							t.Fatal(err)
						}
					}
					got, err := observe(ctx, input)
					if scenario == "exact_rotation" {
						if err != nil || got.APIVersion != apiVersion || got.ClusterAnchor.UID != pin.ClusterNamespaceUID ||
							got.Namespace.UID != pin.NamespaceUID || got.LocalQueue.UID != pin.LocalQueueUID ||
							got.ClusterQueue.UID != pin.ClusterQueueUID || got.ResourceFlavor.UID != pin.FlavorUID || got.ReadStartedAt.IsZero() ||
							got.ReadCompletedAt.Before(got.ReadStartedAt) || got.FlavorPlacement != `{"gpu-model":"A100"}` || reads.Load() != 10 {
							t.Fatalf("unexpected fixture route: %+v err=%v reads=%d", got, err, reads.Load())
						}
						if err := os.WriteFile(path, []byte("test-token-b"), 0600); err != nil {
							t.Fatal(err)
						}
						token.Store("test-token-b")
						if rotated, err := observe(ctx, input); err != nil || rotated.LocalQueue != got.LocalQueue || reads.Load() != 20 {
							t.Fatalf("token rotation failed: %+v err=%v", rotated, err)
						}
						t.Log("real HTTPS GET x10 per sweep pair; fixture API/credentials, no Kubernetes or dispatch authority")
						return
					}
					if !errors.Is(err, ErrInvalidKueueObservation) || got != (KueueQueueRouteObservation{}) ||
						strings.Contains(err.Error(), "wrong-fixture-token") || redirects.Load() != 0 {
						t.Fatalf("expected zero fail-closed route: %+v err=%v redirects=%d", got, err, redirects.Load())
					}
					if (scenario == "invalid_pin" || scenario == "canceled") && reads.Load() != 0 {
						t.Fatalf("invalid input called API: %d", reads.Load())
					}
				})
			}
		})
	}
}

func TestBoundedFlavorPlacement(t *testing.T) {
	for _, tt := range []struct{ raw, want string }{
		{`{}`, ""},
		{`{"nodeLabels":{},"nodeTaints":[],"tolerations":[]}`, ""},
		{`{"nodeLabels":{"preview.ccp.example/gpu-model":"NVIDIA-A100","another":"x"}}`, `{"another":"x","preview.ccp.example/gpu-model":"NVIDIA-A100"}`},
		{`{"nodeLabels":{"bad label":"x"}}`, "unsupported"},
		{`{"nodeLabels":{"model":"x/y"}}`, "unsupported"},
		{`{"nodeTaints":[{"key":"gpu","effect":"NoSchedule"}]}`, "unsupported"},
		{`{"tolerations":[{"operator":"Exists"}]}`, "unsupported"},
		{`{"topologyName":"gpu-topology"}`, "unsupported"},
		{`{"unexpected":{}}`, "unsupported"},
		{`null`, "unsupported"},
		{"", "unsupported"},
		{`{"nodeLabels":null}`, "unsupported"},
	} {
		if got := boundedFlavorPlacement(json.RawMessage(tt.raw)); got != tt.want {
			t.Fatalf("flavor %s: got %q, want %q", tt.raw, got, tt.want)
		}
	}
}

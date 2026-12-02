package kubeinventory

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

type referenceListFunc func(context.Context) (*gpuobservation.PodResourcesResponse, error)

func (f referenceListFunc) List(ctx context.Context) (*gpuobservation.PodResourcesResponse, error) {
	return f(ctx)
}

func TestReferenceReaderUsesOnlyBoundScope(t *testing.T) {
	for _, mode := range []string{"matched", "foreign only", "replaced", "forbidden", "invalid quantity", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			var apiCalls, podCalls, nodeCalls atomic.Int32
			kube, _ := fixtureReader(t, func(w http.ResponseWriter, r *http.Request) {
				apiCalls.Add(1)
				if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer node-reader-token" {
					t.Error("incorrect transport")
					w.WriteHeader(401)
					return
				}
				switch r.URL.Path {
				case "/api/v1/nodes/worker-a":
					uid, quantity := "uid-a", "1"
					if nodeCalls.Add(1) == 2 && mode == "replaced" {
						uid = "uid-b"
					}
					if mode == "redirect" {
						http.Redirect(w, r, "/outside", 302)
						return
					}
					if mode == "invalid quantity" {
						quantity = "5"
					}
					fmt.Fprintf(w, `{"apiVersion":"v1","kind":"Node","metadata":{"name":"worker-a","uid":%q,"resourceVersion":"700"},"status":{"capacity":{"nvidia.com/gpu":"2"},"allocatable":{"nvidia.com/gpu":%q}}}`, uid, quantity)
				case "/api/v1/namespaces/workloads-a/pods":
					if r.URL.Query().Get("fieldSelector") != "spec.nodeName=worker-a" {
						t.Error("missing node restriction")
					}
					if mode == "forbidden" {
						w.WriteHeader(403)
						return
					}
					fmt.Fprint(w, `{"apiVersion":"v1","kind":"PodList","metadata":{"resourceVersion":"702"},"items":[{"metadata":{"namespace":"workloads-a","name":"p","uid":"pod-uid","resourceVersion":"701"},"spec":{"nodeName":"worker-a"}}]}`)
				default:
					t.Errorf("request escaped configured scope: %s", r.URL.Path)
					w.WriteHeader(400)
				}
			})
			kube.now = time.Now
			podResources := referenceListFunc(func(context.Context) (*gpuobservation.PodResourcesResponse, error) {
				podCalls.Add(1)
				pod := func(ns string) gpuobservation.PodResources {
					return gpuobservation.PodResources{Namespace: ns, Name: "p", Containers: []gpuobservation.ContainerResources{{Name: "app", Devices: []gpuobservation.PluginDeviceGroup{{ResourceName: "nvidia.com/gpu", DeviceIDs: []string{"private-id-" + ns}}}}}}
				}
				pods := []gpuobservation.PodResources{pod("outside")}
				if mode != "foreign only" {
					pods = append(pods, pod("workloads-a"))
				}
				return &gpuobservation.PodResourcesResponse{Pods: pods}, nil
			})
			for _, binding := range []NodeReferenceBinding{
				{NodeName: "worker-a", NodeUID: "uid-a", Namespace: "../outside"},
				{NodeName: "../worker-a", NodeUID: "uid-a", Namespace: "workloads-a"},
				{NodeName: "worker-a", NodeUID: "", Namespace: "workloads-a"},
			} {
				if _, err := newNodeReferenceReader(kube, binding, podResources); err == nil {
					t.Fatalf("accepted invalid binding: %+v", binding)
				}
			}
			read, err := newNodeReferenceReader(kube, NodeReferenceBinding{NodeName: "worker-a", NodeUID: "uid-a", Namespace: "workloads-a"}, podResources)
			if err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"tenant-b", "project-a", "nvidia.com/gpu"}, {"tenant-a", "project-b", "nvidia.com/gpu"}, {"tenant-a", "project-a", "other.com/gpu"}} {
				got, err := read.Read(context.Background(), args[0], []string{args[1]}, args[2])
				if !errors.Is(err, ErrScope) || got.Counts != nil {
					t.Fatalf("denial got %+v, %v", got, err)
				}
			}
			if apiCalls.Load() != 0 || podCalls.Load() != 0 {
				t.Fatal("denied scope reached upstream")
			}
			got, err := read.Read(context.Background(), "tenant-a", []string{"project-a"}, "nvidia.com/gpu")
			switch mode {
			case "matched":
				if err != nil || got.State != gpuobservation.ReferencesMatched || got.Counts == nil || got.Counts.SameResourcePluginReferences != 1 || got.Counts.NamespaceClaimReferences != 0 || apiCalls.Load() != 4 || podCalls.Load() != 1 {
					t.Fatalf("got %+v (API %d, kubelet %d), %v", got, apiCalls.Load(), podCalls.Load(), err)
				}
			case "foreign only":
				if err != nil || got.State != gpuobservation.ReferencesUnknown || got.Counts != nil {
					t.Fatalf("foreign only got %+v, %v", got, err)
				}
			default:
				if err == nil || got.State != gpuobservation.ReferencesUnknown || got.Counts != nil {
					t.Fatalf("unsafe partial result %+v, %v", got, err)
				}
				if mode == "forbidden" && (!errors.Is(err, ErrForbidden) || podCalls.Load() != 0) {
					t.Fatalf("RBAC denial did not stop upstream: %v", err)
				}
			}
		})
	}
}

// TestReferenceReaderLiveAPI uses a real API server and scoped service account,
// with a fixture PodResources source. It makes no GPU or kubelet claim.
func TestReferenceReaderLiveAPI(t *testing.T) {
	api := os.Getenv("CCP_REF_TEST_API")
	if api == "" {
		t.Skip("requires a disposable Kubernetes API with the scoped fixture")
	}
	mode := os.Getenv("CCP_REF_TEST_MODE")
	uid := os.Getenv("CCP_REF_TEST_NODE_UID")
	if uid == "" || (mode != "matched" && mode != "denied" && mode != "replaced") {
		t.Fatal("invalid integration test mode or missing test Node UID")
	}
	resourcesCalled := false
	source := referenceListFunc(func(context.Context) (*gpuobservation.PodResourcesResponse, error) {
		resourcesCalled = true
		pod := func(ns string) gpuobservation.PodResources {
			return gpuobservation.PodResources{Namespace: ns, Name: "worker", Containers: []gpuobservation.ContainerResources{{
				Name: "test", Devices: []gpuobservation.PluginDeviceGroup{{ResourceName: "nvidia.com/gpu", DeviceIDs: []string{"fixture-ref-" + ns}}},
			}}}
		}
		return &gpuobservation.PodResourcesResponse{Pods: []gpuobservation.PodResources{pod("sandbox-a"), pod("sandbox-b")}}, nil
	})
	r, err := NewNodeReferenceReader(Config{
		APIServer: api, CAFile: os.Getenv("CCP_REF_TEST_CA"), TokenFile: os.Getenv("CCP_REF_TEST_TOKEN_FILE"),
		ClusterID: "fixture-cluster", TenantID: "fixture-tenant", ProjectID: "fixture-project",
		ResourceNames: []string{"nvidia.com/gpu"}, ObservationTTL: 10 * time.Second,
	}, NodeReferenceBinding{NodeName: "test-gpu", NodeUID: uid, Namespace: "sandbox-a"}, source)
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Read(context.Background(), "fixture-tenant", []string{"fixture-project"}, "nvidia.com/gpu")
	switch mode {
	case "matched":
		if err != nil || got.State != gpuobservation.ReferencesMatched || got.Counts == nil || got.Counts.SameResourcePluginReferences != 1 || !resourcesCalled {
			t.Fatalf("wanted one scoped reference, got %+v, err=%v", got, err)
		}
	case "denied", "replaced":
		if err == nil || (mode == "denied" && !errors.Is(err, ErrForbidden)) || resourcesCalled || got.State != gpuobservation.ReferencesUnknown || got.Counts != nil {
			t.Fatalf("wanted no result/upstream invocation, got %+v, err=%v, resourcesCalled=%v", got, err, resourcesCalled)
		}
	}
}

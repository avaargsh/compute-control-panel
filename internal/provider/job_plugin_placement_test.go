package provider

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

type pluginJobList func(context.Context) (*gpuobservation.PodResourcesResponse, error)

func (f pluginJobList) List(ctx context.Context) (*gpuobservation.PodResourcesResponse, error) {
	return f(ctx)
}

func jobPluginInventory(t *testing.T, mode string) (pd.VerifiedPluginOnlyInventory, pd.InventoryRevisionFence) {
	t.Helper()
	now := time.Now().UTC()
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	scope := pd.Scope{Tenant: "t", Project: "p", Pool: "pool", Model: "model", GPU: "vendor", Shape: "shape", Fabric: "fabric"}
	s := pd.SourceMeta{Scope: scope, ProviderID: "provider", ClusterUID: "cluster", KeyID: "plugin-signer", AdapterID: "plugin", PoolRevision: 1, TopologyRevision: 2, ObservedAtMillis: now.Add(-time.Second).UnixMilli()}
	p := pd.SourcePolicy{Scope: scope, ProviderID: s.ProviderID, ClusterUID: s.ClusterUID, KeyID: s.KeyID, AdapterID: s.AdapterID, PublicKey: pub, ValidFrom: now.Add(-time.Minute), ValidUntil: now.Add(time.Minute), MaxAge: 20 * time.Second}
	c := pd.PluginOnlyInventoryClaim{Source: s, Complete: true, Devices: []pd.PluginOnlyDevice{
		{PhysicalUID: "physical-a", NodeUID: "node-uid-a", ResourceName: testPluginResource, PluginDeviceID: "opaque", State: "FREE", WholeDevice: true},
		{PhysicalUID: "physical-b", NodeUID: "node-uid-b", ResourceName: testPluginResource, PluginDeviceID: "opaque", State: "ACTIVE", WholeDevice: true},
	}}
	if mode == "mixed signed class" {
		c.Devices[1].ResourceName = "other.example/gpu"
	}
	payload, err := pd.PluginOnlyInventorySigningBytes(c)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := pd.VerifyPluginOnlyInventory(now, c, ed25519.Sign(key, payload), p)
	if err != nil {
		t.Fatal(err)
	}
	f := pd.InventoryRevisionFence{Scope: scope, ProviderID: s.ProviderID, ClusterUID: s.ClusterUID, PoolRevision: s.PoolRevision, TopologyRevision: s.TopologyRevision}
	if mode == "fence drift" {
		f.TopologyRevision++
	}
	return inv, f
}

// Actual reader over pinned TLS plus real Ed25519 signatures. No test
// Kubernetes cluster, hardware, socket or underlying vendor claims are implied.
func TestCollectJobPluginPlacement(t *testing.T) {
	for _, mode := range []string{"two nodes", "same Node conflict", "foreign owner conflict", "unknown stable", "unknown drift", "reference drift", "Node revision drift", "roster drift", "Pod revision drift", "partial references", "extra reference", "wrong container", "wrong resource", "DRA reference", "missing route", "extra route", "duplicate Node UID", "wrong Node UID", "wrong route", "fence drift", "mixed signed class", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			q, job, a, b, foreign := pluginRosterFixture()
			if mode == "same Node conflict" {
				b = strings.Replace(b, "node-b", "node-a", 1)
			}
			inv, fence := jobPluginInventory(t, mode)
			var jobs, lists, nodeA, nodeB, scopedA, scopedB atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("write attempted %s", r.Method)
					http.Error(w, "denied", 405)
					return
				}
				switch r.URL.Path {
				case "/apis/batch/v1/namespaces/ns/jobs/job":
					jobs.Add(1)
					fmt.Fprint(w, job)
				case "/api/v1/namespaces/ns/pods":
					if r.URL.RawQuery == "" {
						n := lists.Add(1)
						pb := b
						if n == 2 && mode == "roster drift" {
							pb = strings.Replace(b, "pod-rv", "new-rv", 1)
						}
						fmt.Fprint(w, pluginPodList(pb, foreign, a))
						return
					}
					if r.URL.Query().Get("limit") != "100" {
						t.Errorf("bad scoped list %s", r.URL)
						http.Error(w, "denied", 400)
						return
					}
					switch r.URL.Query().Get("fieldSelector") {
					case "spec.nodeName=node-a":
						n := scopedA.Add(1)
						pa := a
						if n == 2 && mode == "Pod revision drift" {
							pa = strings.Replace(a, "pod-rv", "new-rv", 1)
						}
						items := []string{foreign, pa}
						if mode == "same Node conflict" {
							items = append(items, b)
						}
						fmt.Fprint(w, pluginPodList(items...))
					case "spec.nodeName=node-b":
						scopedB.Add(1)
						fmt.Fprint(w, pluginPodList(b))
					default:
						t.Errorf("unscoped request %s", r.URL)
						http.Error(w, "denied", 400)
					}
				case "/api/v1/nodes/node-a", "/api/v1/nodes/node-b":
					name, uid, n := "node-a", "node-uid-a", int32(0)
					if r.URL.Path == "/api/v1/nodes/node-a" {
						n = nodeA.Add(1)
					} else {
						name, uid, n = "node-b", "node-uid-b", nodeB.Add(1)
					}
					rv := "node-rv"
					if mode == "Node revision drift" && name == "node-a" && n >= 3 {
						rv = "new-node-rv"
					}
					fmt.Fprintf(w, `{"apiVersion":"v1","kind":"Node","metadata":{"name":%q,"uid":%q,"resourceVersion":%q}}`, name, uid, rv)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			client := srv.Client()
			client.Timeout = 2 * time.Second
			reader, err := NewKubernetesObservationReader(srv.URL, client)
			if err != nil {
				t.Fatal(err)
			}
			rpcA, rpcB := 0, 0
			pod := func(name, id string) gpuobservation.PodResources {
				group := gpuobservation.PluginDeviceGroup{ResourceName: testPluginResource, DeviceIDs: []string{id}}
				return gpuobservation.PodResources{Namespace: "ns", Name: name, Containers: []gpuobservation.ContainerResources{{Name: "model", Devices: []gpuobservation.PluginDeviceGroup{group}}, {Name: "sidecar", Devices: []gpuobservation.PluginDeviceGroup{group}}}}
			}
			ka := pluginJobList(func(ctx context.Context) (*gpuobservation.PodResourcesResponse, error) {
				rpcA++
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("unbounded request")
				}
				id := "opaque"
				if mode == "unknown stable" || mode == "unknown drift" {
					id = "unknown"
				}
				if rpcA == 2 && (mode == "unknown drift" || mode == "reference drift") {
					id = "changed"
				}
				pa := pod("pod-a", id)
				switch mode {
				case "partial references":
					pa.Containers = pa.Containers[:1]
				case "extra reference":
					pa.Containers[0].Devices[0].DeviceIDs = []string{id, "extra"}
				case "wrong container":
					pa.Containers[0].Name = "other"
				case "wrong resource":
					pa.Containers[0].Devices[0].ResourceName = "other.example/gpu"
				case "DRA reference":
					pa.Containers[0].Claims = []gpuobservation.ClaimReference{{Namespace: "ns", Name: "hidden-claim"}}
				}
				private := pod("private", "opaque")
				private.Namespace = "other"
				out := []gpuobservation.PodResources{private, pa}
				if mode == "same Node conflict" {
					out = append(out, pod("pod-b", "opaque"))
				}
				if mode == "foreign owner conflict" {
					out = append(out, pod("foreign", "opaque"))
				}
				return &gpuobservation.PodResourcesResponse{Pods: out}, nil
			})
			kb := pluginJobList(func(context.Context) (*gpuobservation.PodResourcesResponse, error) {
				rpcB++
				return &gpuobservation.PodResourcesResponse{Pods: []gpuobservation.PodResources{pod("pod-b", "opaque")}}, nil
			})
			sources := []JobPluginNodeSource{{NodeName: "node-b", NodeUID: "node-uid-b", Kubelet: kb}, {NodeName: "node-a", NodeUID: "node-uid-a", Kubelet: ka}}
			switch mode {
			case "same Node conflict":
				sources = sources[1:]
			case "missing route":
				sources = sources[:1]
			case "extra route":
				sources = append(sources, JobPluginNodeSource{NodeName: "node-c", NodeUID: "node-uid-c", Kubelet: kb})
			case "duplicate Node UID":
				sources[0].NodeUID = sources[1].NodeUID
			case "wrong Node UID":
				sources[0].NodeUID = "wrong"
			case "wrong route":
				sources[0].NodeName = "other"
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if mode == "canceled" {
				cancel()
			}
			out, err := reader.CollectJobPluginPlacement(ctx, q, testPluginResource, inv, fence, sources, 5*time.Second)
			wantN, wantUnmapped := 2, 0
			var wantConflicts, wantFree []string
			switch mode {
			case "two nodes":
				wantFree = []string{"physical-a"}
			case "same Node conflict":
				wantN = 1
				wantConflicts = []string{"physical-a"}
				wantFree = []string{"physical-a"}
			case "foreign owner conflict":
				wantConflicts = []string{"physical-a"}
				wantFree = []string{"physical-a"}
			case "unknown stable":
				wantN = 1
				wantUnmapped = 2
			default:
				if err == nil || !reflect.DeepEqual(out, JobPluginPlacement{}) {
					t.Fatalf("unsafe result %+v %v", out, err)
				}
				if (mode == "missing route" || mode == "extra route" || mode == "duplicate Node UID" || mode == "wrong route") && rpcA+rpcB != 0 {
					t.Fatal("invalid routes reached kubelet")
				}
				if (mode == "fence drift" || mode == "mixed signed class" || mode == "canceled") && jobs.Load() != 0 {
					t.Fatal("invalid authority reached API")
				}
				return
			}
			if err != nil || len(out.Members) != 2 || out.Members[0].PodUID != "uid-a" || out.Members[1].PodUID != "uid-b" ||
				out.InventoryDigest != inv.ContentDigest() || out.PoolFence != fence || out.DistinctSignedDeviceCandidates != wantN ||
				out.UnmappedPluginReferences != wantUnmapped || !reflect.DeepEqual(out.ConflictingPhysicalCandidates, wantConflicts) ||
				!reflect.DeepEqual(out.DeclaredFreeConflictCandidates, wantFree) || !out.ObservedThrough.Before(out.ValidUntil) ||
				jobs.Load() != 4 || lists.Load() != 2 || rpcA != 2 || (mode != "same Node conflict" && rpcB != 2) {
				t.Fatalf("placement %+v err=%v job=%d list=%d rpc=(%d,%d)", out, err, jobs.Load(), lists.Load(), rpcA, rpcB)
			}
			if mode != "unknown stable" && (len(out.Members[0].Devices) != 1 || out.Members[0].Devices[0].PluginReferences != 2) {
				t.Fatalf("wrong candidate %+v", out.Members[0])
			}
			for _, p := range out.Members {
				if !p.ValidUntil.Equal(out.ValidUntil) {
					t.Fatal("member outlives observation")
				}
			}
		})
	}
}

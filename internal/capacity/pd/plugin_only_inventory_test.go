package pd

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

func pluginOnlyFixture(t *testing.T) (time.Time, PluginOnlyInventoryClaim, SourcePolicy, ed25519.PrivateKey, InventoryRevisionFence) {
	t.Helper()
	now := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{Tenant: "t", Project: "p", Pool: "pool", Model: "model", GPU: "vendor", Shape: "shape", Fabric: "fabric"}
	s := SourceMeta{Scope: scope, ClusterUID: "cluster", ProviderID: "provider", KeyID: "plugin-key", AdapterID: "plugin-only-adapter", PoolRevision: 7, TopologyRevision: 9, ObservedAtMillis: now.Add(-4 * time.Second).UnixMilli()}
	p := SourcePolicy{Scope: scope, ClusterUID: s.ClusterUID, ProviderID: s.ProviderID, KeyID: s.KeyID, AdapterID: s.AdapterID, PublicKey: pub, ValidFrom: now.Add(-time.Minute), ValidUntil: now.Add(time.Minute), MaxAge: 10 * time.Second}
	c := PluginOnlyInventoryClaim{Source: s, Complete: true, Devices: []PluginOnlyDevice{
		{PhysicalUID: "physical-a", NodeUID: "node-a", ResourceName: "vendor.example/gpu", PluginDeviceID: "opaque-1", State: "FREE", WholeDevice: true},
		{PhysicalUID: "physical-b", NodeUID: "node-a", ResourceName: "vendor.example/gpu", PluginDeviceID: "opaque-2", State: "ACTIVE", WholeDevice: true},
		{PhysicalUID: "physical-c", NodeUID: "node-b", ResourceName: "vendor.example/gpu", PluginDeviceID: "opaque-1", State: "UNKNOWN", WholeDevice: true},
	}}
	f := InventoryRevisionFence{Scope: scope, ProviderID: s.ProviderID, ClusterUID: s.ClusterUID, PoolRevision: s.PoolRevision, TopologyRevision: s.TopologyRevision}
	return now, c, p, key, f
}

func signPluginOnly(t *testing.T, c PluginOnlyInventoryClaim, k ed25519.PrivateKey) []byte {
	t.Helper()
	b, err := PluginOnlyInventorySigningBytes(c)
	if err != nil {
		t.Fatal(err)
	}
	return ed25519.Sign(k, b)
}

func TestVerifyPluginOnlyInventory(t *testing.T) {
	for _, name := range []string{"valid", "incomplete", "empty", "unsorted", "duplicate physical across nodes", "duplicate native across class", "shared", "empty identity", "space", "invalid state", "wrong project", "wrong cluster", "wrong signer", "wrong adapter", "wrong domain", "tampered", "expired", "future", "revoked policy", "zero revision"} {
		t.Run(name, func(t *testing.T) {
			now, c, p, key, _ := pluginOnlyFixture(t)
			switch name {
			case "incomplete":
				c.Complete = false
			case "empty":
				c.Devices = nil
			case "unsorted":
				c.Devices[0], c.Devices[1] = c.Devices[1], c.Devices[0]
			case "duplicate physical across nodes":
				c.Devices[2].PhysicalUID = c.Devices[1].PhysicalUID
			case "duplicate native across class":
				c.Devices[1].PluginDeviceID = c.Devices[0].PluginDeviceID
				c.Devices[1].ResourceName = "other.example/gpu"
			case "shared":
				c.Devices[0].WholeDevice = false
			case "empty identity":
				c.Devices[0].NodeUID = ""
			case "space":
				c.Devices[0].PluginDeviceID = "opaque 1"
			case "invalid state":
				c.Devices[0].State = "READY"
			case "wrong project":
				p.Scope.Project = "foreign"
			case "wrong cluster":
				p.ClusterUID = "foreign"
			case "wrong signer":
				p.PublicKey, _, _ = ed25519.GenerateKey(nil)
			case "wrong adapter":
				p.AdapterID = "foreign"
			case "expired":
				now = time.UnixMilli(c.Source.ObservedAtMillis).Add(p.MaxAge)
			case "future":
				c.Source.ObservedAtMillis = now.Add(time.Second).UnixMilli()
			case "revoked policy":
				p.ValidUntil = now
			case "zero revision":
				c.Source.TopologyRevision = 0
			}
			sig := signPluginOnly(t, c, key)
			switch name {
			case "wrong domain":
				b, err := signedPayload("ccp/pd-physical-inventory/v1\x00", c)
				if err != nil {
					t.Fatal(err)
				}
				sig = ed25519.Sign(key, b)
			case "tampered":
				c.Devices[0].State = "ACTIVE"
			}
			got, err := VerifyPluginOnlyInventory(now, c, sig, p)
			if name != "valid" {
				if err == nil || !reflect.DeepEqual(got, VerifiedPluginOnlyInventory{}) {
					t.Fatalf("accepted invalid declaration: %+v %v", got, err)
				}
				return
			}
			if err != nil || !digest(got.ContentDigest()) || len(got.Devices()) != 3 || !got.ValidUntil().Equal(now.Add(6*time.Second)) {
				t.Fatalf("valid signed inventory: %+v %v", got, err)
			}
			c.Devices[0].PhysicalUID = "modified"
			copy := got.Devices()
			copy[0].PhysicalUID = "modified again"
			if got.Devices()[0].PhysicalUID != "physical-a" {
				t.Fatal("receipt retained mutable data")
			}
		})
	}
}

func TestProjectPluginOnlyPodCandidates(t *testing.T) {
	for _, name := range []string{"two references one candidate", "two devices", "other class unmapped", "unknown only", "foreign owner conflict", "foreign only ignored", "foreign claim allowed", "different node unmapped", "target claim denied", "wrong pod uid", "wrong pod rv", "wrong node name", "deleting", "missing target", "no positives", "duplicate ref", "wrong node", "missing node revision", "wrong namespace", "wrong pool revision", "wrong topology revision", "wrong provider", "expired declaration", "stale observation", "observation before declaration", "zero receipt", "expiry capped by observation"} {
		t.Run(name, func(t *testing.T) {
			now, c, p, key, f := pluginOnlyFixture(t)
			inv, err := VerifyPluginOnlyInventory(now, c, signPluginOnly(t, c, key), p)
			if err != nil {
				t.Fatal(err)
			}
			target := gpuobservation.PodIdentity{Namespace: "ns", Name: "target", UID: "pod", ResourceVersion: "42", NodeName: "node-name"}
			foreign := gpuobservation.PodIdentity{Namespace: "ns", Name: "foreign", UID: "other-uid", ResourceVersion: "43", NodeName: "node-name"}
			ref := gpuobservation.PluginAssignment{Namespace: "ns", Pod: target.Name, Container: "a", ResourceName: c.Devices[0].ResourceName, DeviceID: c.Devices[0].PluginDeviceID}
			obs := gpuobservation.CorrelatedObservation{Namespace: "ns", NodeUID: "node-a", NodeResourceVersion: "node-rv", Pods: []gpuobservation.PodIdentity{target}, Snapshot: gpuobservation.PodResourceSnapshot{
				StartedAt: now.Add(-2 * time.Second), FinishedAt: now.Add(-time.Second), PluginAssignments: []gpuobservation.PluginAssignment{ref},
			}}
			add := func(pod, container, resource, id string) {
				obs.Snapshot.PluginAssignments = append(obs.Snapshot.PluginAssignments, gpuobservation.PluginAssignment{Namespace: "ns", Pod: pod, Container: container, ResourceName: resource, DeviceID: id})
			}
			age := 10 * time.Second
			node := "node-a"
			switch name {
			case "two references one candidate":
				add(target.Name, "b", ref.ResourceName, ref.DeviceID)
			case "two devices":
				add(target.Name, "a", ref.ResourceName, "opaque-2")
			case "other class unmapped":
				add(target.Name, "a", "other.example/gpu", ref.DeviceID)
			case "unknown only":
				obs.Snapshot.PluginAssignments[0].DeviceID = "unknown"
			case "foreign owner conflict":
				obs.Pods = append(obs.Pods, foreign)
				add(foreign.Name, "a", ref.ResourceName, ref.DeviceID)
			case "foreign only ignored":
				obs.Pods = append(obs.Pods, foreign)
				add(foreign.Name, "a", ref.ResourceName, "opaque-2")
			case "foreign claim allowed":
				obs.Pods = append(obs.Pods, foreign)
				obs.Snapshot.ClaimReferences = []gpuobservation.ClaimAssignment{{Namespace: "ns", Pod: foreign.Name, Container: "a", ClaimNamespace: "ns", ClaimName: "claim"}}
			case "different node unmapped":
				node = "node-b"
				obs.NodeUID = node
				obs.Snapshot.PluginAssignments[0].DeviceID = "opaque-2"
			case "target claim denied":
				obs.Snapshot.ClaimReferences = []gpuobservation.ClaimAssignment{{Namespace: "ns", Pod: target.Name, Container: "a", ClaimNamespace: "ns", ClaimName: "claim"}}
			case "wrong pod uid":
				target.UID = "replacement"
			case "wrong pod rv":
				target.ResourceVersion = "43"
			case "wrong node name":
				target.NodeName = "other"
			case "deleting":
				target.Deleting = true
			case "missing target":
				target.Name = "other"
				target.UID = "unknown"
			case "no positives":
				obs.Pods = nil
				obs.Snapshot.PluginAssignments = nil
			case "duplicate ref":
				obs.Snapshot.PluginAssignments = append(obs.Snapshot.PluginAssignments, ref)
			case "wrong node":
				obs.NodeUID = "foreign"
			case "missing node revision":
				obs.NodeResourceVersion = ""
			case "wrong namespace":
				obs.Namespace = "foreign"
			case "wrong pool revision":
				f.PoolRevision++
			case "wrong topology revision":
				f.TopologyRevision++
			case "wrong provider":
				f.ProviderID = "foreign"
			case "expired declaration":
				now = inv.ValidUntil()
			case "stale observation":
				age = 2 * time.Second
			case "observation before declaration":
				obs.Snapshot.StartedAt = now.Add(-5 * time.Second)
			case "zero receipt":
				inv = VerifiedPluginOnlyInventory{}
			case "expiry capped by observation":
				age = 3 * time.Second
			}
			got, err := ProjectPluginOnlyPodCandidates(now, inv, f, node, "ns", target, obs, age)
			n, refs, unmapped, conflict := 1, 1, 0, false
			switch name {
			case "two references one candidate":
				refs = 2
			case "two devices":
				n = 2
			case "other class unmapped":
				unmapped = 1
			case "unknown only", "different node unmapped":
				n = 0
				unmapped = 1
			case "foreign owner conflict":
				conflict = true
			case "foreign only ignored", "foreign claim allowed", "expiry capped by observation":
			default:
				if err == nil || !reflect.DeepEqual(got, PluginOnlyPodCandidates{}) {
					t.Fatalf("unsafe candidate: %+v %v", got, err)
				}
				return
			}
			if err != nil || len(got.Devices) != n || got.UnmappedPluginReferences != unmapped || got.PodUID != target.UID || got.PodResourceVersion != target.ResourceVersion || got.NodeUID != node || got.InventoryDigest != inv.ContentDigest() || !got.ValidUntil.Equal(earlier(inv.ValidUntil(), obs.Snapshot.StartedAt.Add(age))) {
				t.Fatalf("got %+v %v", got, err)
			}
			if n > 0 && got.Devices[0] != (PluginOnlyCandidate{PhysicalUID: "physical-a", DeclaredState: "FREE", PluginReferences: refs, OwnerConflict: conflict, ConflictsWithDeclaredFree: true}) {
				t.Fatalf("unexpected candidate %+v", got.Devices)
			}
			if n == 2 && got.Devices[1] != (PluginOnlyCandidate{PhysicalUID: "physical-b", DeclaredState: "ACTIVE", PluginReferences: 1}) {
				t.Fatalf("unexpected second candidate %+v", got.Devices)
			}
		})
	}
}

type pluginOnlyListReader func(context.Context) (*gpuobservation.PodResourcesResponse, error)

func (f pluginOnlyListReader) List(ctx context.Context) (*gpuobservation.PodResourcesResponse, error) {
	return f(ctx)
}

// Real signature and unchanged scoped API/kubelet collector; external transport
// and vendor identifiers are synthetic, not a physical GPU/driver test.
func TestPluginOnlyInventoryScopedCollection(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("pod_replaced=%t", changed), func(t *testing.T) {
			_, c, p, key, f := pluginOnlyFixture(t)
			now := time.Now().UTC()
			c.Source.ObservedAtMillis = now.Add(-time.Second).UnixMilli()
			p.ValidFrom, p.ValidUntil = now.Add(-time.Minute), now.Add(time.Minute)
			inv, err := VerifyPluginOnlyInventory(now, c, signPluginOnly(t, c, key), p)
			if err != nil {
				t.Fatal(err)
			}
			nodes, pods, rpc := 0, 0, 0
			read := func(ctx context.Context, path string, out any) error {
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("missing collection deadline")
				}
				u, err := url.Parse(path)
				if err != nil {
					return err
				}
				var b string
				switch u.Path {
				case "/api/v1/nodes/node-name":
					nodes++
					b = `{"apiVersion":"v1","kind":"Node","metadata":{"name":"node-name","uid":"node-a","resourceVersion":"node-rv"}}`
				case "/api/v1/namespaces/ns/pods":
					pods++
					if u.Query().Get("fieldSelector") != "spec.nodeName=node-name" || u.Query().Get("limit") != "100" {
						t.Fatalf("not scoped: %s", path)
					}
					uid := "pod"
					if changed && pods == 2 {
						uid = "replacement"
					}
					b = fmt.Sprintf(`{"apiVersion":"v1","kind":"PodList","metadata":{"resourceVersion":"list"},"items":[{"metadata":{"namespace":"ns","name":"target","uid":%q,"resourceVersion":"42"},"spec":{"nodeName":"node-name"}}]}`, uid)
				default:
					t.Fatalf("unexpected path %s", path)
				}
				return json.Unmarshal([]byte(b), out)
			}
			group := gpuobservation.PluginDeviceGroup{ResourceName: "vendor.example/gpu", DeviceIDs: []string{"opaque-1"}}
			reader := pluginOnlyListReader(func(ctx context.Context) (*gpuobservation.PodResourcesResponse, error) {
				rpc++
				if nodes != 1 || pods != 1 {
					t.Fatal("RPC outside identity bracket")
				}
				return &gpuobservation.PodResourcesResponse{Pods: []gpuobservation.PodResources{
					{Namespace: "ns", Name: "target", Containers: []gpuobservation.ContainerResources{{Name: "a", Devices: []gpuobservation.PluginDeviceGroup{group}}, {Name: "b", Devices: []gpuobservation.PluginDeviceGroup{group}}}},
					{Namespace: "other", Name: "private", Containers: []gpuobservation.ContainerResources{{Name: "x", Devices: []gpuobservation.PluginDeviceGroup{group}}}},
				}}, nil
			})
			ob, err := gpuobservation.CollectScopedIdentity(t.Context(), read, reader, "node-name", "node-a", "ns", 5*time.Second)
			if changed {
				if err == nil || len(ob.Pods) != 0 {
					t.Fatal("replacement accepted")
				}
				return
			}
			if err != nil || nodes != 2 || pods != 2 || rpc != 1 || len(ob.Snapshot.PluginAssignments) != 2 {
				t.Fatalf("collection: %+v %v calls %d/%d/%d", ob, err, nodes, pods, rpc)
			}
			target := gpuobservation.PodIdentity{Namespace: "ns", Name: "target", UID: "pod", ResourceVersion: "42", NodeName: "node-name"}
			got, err := ProjectPluginOnlyPodCandidates(time.Now().UTC(), inv, f, "node-a", "ns", target, ob, 5*time.Second)
			if err != nil || len(got.Devices) != 1 || got.Devices[0].PluginReferences != 2 || got.Devices[0].OwnerConflict || got.UnmappedPluginReferences != 0 {
				t.Fatalf("projection: %+v %v", got, err)
			}
		})
	}
}

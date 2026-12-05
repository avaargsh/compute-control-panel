package observation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

func networkHostFixture(t *testing.T) HostNetworkRoute {
	t.Helper()
	root := networkFixture(t)
	route := HostNetworkRoute{
		Scope:     hostidentity.ObservationScope{TenantID: "tenant-a", HostID: "host-a", ProviderID: "provider-a", ClusterScope: "cluster-a", NodeUID: "node-a"},
		SysfsRoot: root,
		GPUs: []GPUDeviceRoute{
			{DeviceID: "gpu-2", BDF: "0000:03:00.0", Vendor: "0x1234", Device: "0x5678"},
			{DeviceID: "gpu-1", BDF: "0000:02:00.0", Vendor: "0x1234", Device: "0x5678"},
			{DeviceID: "gpu-3", BDF: "0000:04:00.0", Vendor: "0x1234", Device: "0x5678"},
		},
	}
	for i, g := range route.GPUs {
		p := filepath.Join(root, "devices/pci0000:00", g.BDF)
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../../../devices/pci0000:00/"+g.BDF, filepath.Join(root, "bus/pci/devices", g.BDF)); err != nil {
			t.Fatal(err)
		}
		// Synthetic values, deliberately not a vendor claim.
		numa := []string{"1\n", "0\n", "-1\n"}[i]
		for n, v := range map[string]string{"vendor": g.Vendor + "\n", "device": g.Device + "\n", "class": "0x120000\n", "numa_node": numa} {
			if err := os.WriteFile(filepath.Join(p, n), []byte(v), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return route
}

func freshNetworkHostReceipt(t *testing.T, ctx context.Context, scope hostidentity.ObservationScope, base time.Time, seq int64, leaseVersion string, maxAge time.Duration) hostidentity.HostLivenessReceipt {
	t.Helper()
	live, err := hostidentity.ObserveHostLiveness(ctx, scope, func(context.Context) (hostidentity.HeartbeatObservation, error) {
		return hostidentity.HeartbeatObservation{Scope: scope, Epoch: 1, Sequence: seq, ObservedAt: time.Now().UTC(), LastRecordedAt: base, Freshness: hostidentity.HeartbeatFreshness{State: hostidentity.HeartbeatFresh, ExpiresAt: base.Add(time.Minute)}}, nil
	}, func(context.Context) (hostidentity.NodeLeaseEvidence, error) {
		return hostidentity.NodeLeaseEvidence{Scope: scope, ObservedAt: time.Now().UTC(), ExpiresAt: base.Add(time.Minute), NodeResourceVersion: "node-rv", LeaseUID: "lease-uid", LeaseResourceVersion: leaseVersion, Fresh: true}, nil
	}, maxAge)
	if err != nil {
		t.Fatal(err)
	}
	receipt, ok := live.Receipt()
	if !ok {
		t.Fatalf("fixture receipt: %+v", live)
	}
	return receipt
}

func TestObserveHostNetworkTopologyNUMA(t *testing.T) {
	route := networkHostFixture(t)
	base := time.Now().UTC().Add(-time.Second)
	var calls int
	var firstExpiry time.Time
	got, err := ObserveHostNetworkTopology(context.Background(), route, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		calls++
		if scope != route.Scope {
			t.Fatal(scope)
		}
		r := freshNetworkHostReceipt(t, ctx, scope, base, 7, "lease-rv", 5*time.Second)
		if calls == 1 {
			_, firstExpiry, _ = r.Window(scope, time.Now().UTC())
		}
		return r, nil
	}, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || got.Scope != route.Scope || got.ExpiresAt.IsZero() || got.ExpiresAt.After(firstExpiry) || !got.ExpiresAt.After(got.Network.FinishedAt) {
		t.Fatalf("incorrect bracket: %+v calls=%d", got, calls)
	}
	if len(got.GPUs) != 3 || got.GPUs[0].DeviceID != "gpu-1" || got.GPUs[0].PCI.BDF != "0000:02:00.0" || got.GPUs[0].Class != "0x120000" || *got.GPUs[0].PCI.NUMANode != 0 {
		t.Fatalf("GPUs: %+v", got.GPUs)
	}
	want := []GPUNetworkNUMARelation{
		{GPUDeviceID: "gpu-1", NetworkBDF: "0000:01:00.0", Relation: NUMASame},
		{GPUDeviceID: "gpu-2", NetworkBDF: "0000:01:00.0", Relation: NUMADifferent},
		{GPUDeviceID: "gpu-3", NetworkBDF: "0000:01:00.0", Relation: NUMAUnknown},
	}
	if !reflect.DeepEqual(got.Relations, want) {
		t.Fatalf("relations: %+v", got.Relations)
	}
	// HCA and NIC share a BDF: the relation is represented once, while
	// the raw observation retains both references.
	if len(got.Network.Interfaces) != 2 || len(got.Network.RDMADevices) != 1 {
		t.Fatal(got.Network)
	}
	if route.GPUs[0].DeviceID != "gpu-2" {
		t.Fatal("route modified")
	}
}

func TestObserveHostNetworkTopologyRejectsUntrustedReceipts(t *testing.T) {
	for _, tc := range []string{"foreign first", "foreign second", "cached first", "cached second", "changed sequence", "changed lease", "reader error", "cancel after read", "expired initial"} {
		t.Run(tc, func(t *testing.T) {
			route := networkHostFixture(t)
			base := time.Now().UTC().Add(-time.Second)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cached := freshNetworkHostReceipt(t, ctx, route.Scope, base, 7, "lease-rv", 5*time.Second)
			calls := 0
			var first hostidentity.HostLivenessReceipt
			got, err := ObserveHostNetworkTopology(ctx, route, func(readCtx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
				calls++
				seq, lease := int64(7), "lease-rv"
				switch tc {
				case "foreign first":
					if calls == 1 {
						scope.HostID = "other"
					}
				case "foreign second":
					if calls == 2 {
						scope.NodeUID = "other"
					}
				case "cached first":
					if calls == 1 {
						return cached, nil
					}
				case "cached second":
					if calls == 2 {
						return first, nil
					}
				case "changed sequence":
					if calls == 2 {
						seq++
					}
				case "changed lease":
					if calls == 2 {
						lease = "changed"
					}
				case "reader error":
					if calls == 2 {
						return hostidentity.HostLivenessReceipt{}, errors.New("read failed")
					}
				}
				age := 5 * time.Second
				if tc == "expired initial" && calls == 1 {
					age = 20 * time.Millisecond
				}
				r := freshNetworkHostReceipt(t, readCtx, scope, base, seq, lease, age)
				if calls == 1 {
					first = r
					if tc == "cancel after read" {
						cancel()
					}
					if tc == "expired initial" {
						time.Sleep(25 * time.Millisecond)
					}
				}
				return r, nil
			}, 10*time.Second)
			if err == nil || !reflect.DeepEqual(got, HostNetworkObservation{}) {
				t.Fatalf("accepted %s: %+v %v", tc, got, err)
			}
			if (tc == "foreign first" || tc == "cached first" || tc == "cancel after read" || tc == "expired initial") && calls != 1 {
				t.Fatalf("unexpected reads %d", calls)
			}
		})
	}
}

func TestObserveHostNetworkTopologyRejectsRouteAndPCIMismatch(t *testing.T) {
	for _, tc := range []string{"duplicate ID", "duplicate BDF", "path BDF", "missing BDF", "wrong vendor", "wrong device", "wrong class", "NIC as GPU", "missing class", "invalid NUMA", "invalid scope", "relative root", "empty GPU set"} {
		t.Run(tc, func(t *testing.T) {
			route := networkHostFixture(t)
			base := time.Now().UTC().Add(-time.Second)
			g := &route.GPUs[0]
			p := filepath.Join(route.SysfsRoot, "bus/pci/devices", g.BDF)
			switch tc {
			case "duplicate ID":
				g.DeviceID = route.GPUs[1].DeviceID
			case "duplicate BDF":
				g.BDF = route.GPUs[1].BDF
			case "path BDF":
				g.BDF = "../bad"
			case "missing BDF":
				g.BDF = "0000:07:00.0"
			case "wrong vendor":
				g.Vendor = "0x0123"
			case "wrong device":
				g.Device = "0x0123"
			case "wrong class":
				if err := os.WriteFile(filepath.Join(p, "class"), []byte("0x020000\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "NIC as GPU":
				g.BDF = "0000:01:00.0"
			case "missing class":
				if err := os.Remove(filepath.Join(p, "class")); err != nil {
					t.Fatal(err)
				}
			case "invalid NUMA":
				if err := os.WriteFile(filepath.Join(p, "numa_node"), []byte("-2\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "invalid scope":
				route.Scope.NodeUID = ""
			case "relative root":
				route.SysfsRoot = "."
			case "empty GPU set":
				route.GPUs = nil
			}
			calls := 0
			got, err := ObserveHostNetworkTopology(context.Background(), route, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
				calls++
				return freshNetworkHostReceipt(t, ctx, scope, base, 7, "lease-rv", 5*time.Second), nil
			}, 10*time.Second)
			if err == nil || !reflect.DeepEqual(got, HostNetworkObservation{}) {
				t.Fatalf("accepted %s: %+v %v", tc, got, err)
			}
			switch tc {
			case "duplicate ID", "duplicate BDF", "path BDF", "invalid scope", "relative root", "empty GPU set":
				if calls != 0 {
					t.Fatalf("invalid route read %d times", calls)
				}
			default:
				if calls != 1 {
					t.Fatalf("invalid PCI read %d times", calls)
				}
			}
		})
	}
}

func TestObserveHostNetworkTopologyMissingNUMA(t *testing.T) {
	route := networkHostFixture(t)
	p := filepath.Join(route.SysfsRoot, "bus/pci/devices/0000:01:00.0/numa_node")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Add(-time.Second)
	got, err := ObserveHostNetworkTopology(context.Background(), route, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		return freshNetworkHostReceipt(t, ctx, scope, base, 7, "lease-rv", 5*time.Second), nil
	}, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Relations) != 3 {
		t.Fatal(got.Relations)
	}
	for _, r := range got.Relations {
		if r.Relation != NUMAUnknown {
			t.Fatalf("inferred from missing NUMA: %+v", r)
		}
	}
}

func TestObserveHostNetworkTopologySecondExpiryBoundsAndEmptyNetwork(t *testing.T) {
	route := networkHostFixture(t)
	// Remove class references, not the GPU PCI functions. This is a view
	// without direct NIC/HCA evidence, not a proof of physical absence.
	for _, p := range []string{"class/net/enp1s0", "class/infiniband/mlx5_0"} {
		if err := os.Remove(filepath.Join(route.SysfsRoot, p)); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Now().UTC().Add(-time.Second)
	calls := 0
	var secondExpiry time.Time
	got, err := ObserveHostNetworkTopology(context.Background(), route, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		calls++
		age := 5 * time.Second
		if calls == 2 {
			age = 2 * time.Second
		}
		r := freshNetworkHostReceipt(t, ctx, scope, base, 7, "lease-rv", age)
		if calls == 2 {
			_, secondExpiry, _ = r.Window(scope, time.Now().UTC())
		}
		return r, nil
	}, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !got.ExpiresAt.Equal(secondExpiry) || len(got.GPUs) != 3 || got.Relations == nil || len(got.Relations) != 0 {
		t.Fatalf("unexpected projection: %+v second expiry %v", got, secondExpiry)
	}
}

func TestRelateGPUNetworkNUMADistinctFunctions(t *testing.T) {
	zero, one, unknown := 0, 1, -1
	network := NetworkSnapshot{
		Interfaces: []NetworkInterface{
			{Name: "eth-b", PCI: &NetworkPCI{BDF: "0000:20:00.0", NUMANode: &one}},
			{Name: "eth-a", PCI: &NetworkPCI{BDF: "0000:10:00.0", NUMANode: &zero}},
			{Name: "eth-unknown", PCI: &NetworkPCI{BDF: "0000:30:00.0", NUMANode: &unknown}},
		},
		RDMADevices: []NetworkRDMADevice{{Name: "rdma-a", PCI: &NetworkPCI{BDF: "0000:10:00.0", NUMANode: &zero}}},
	}
	gpus := []ObservedGPUDevice{{DeviceID: "gpu-a", PCI: NetworkPCI{BDF: "0000:40:00.0", NUMANode: &zero}}}
	got, err := relateGPUNetworkNUMA(network, gpus)
	want := []GPUNetworkNUMARelation{
		{GPUDeviceID: "gpu-a", NetworkBDF: "0000:10:00.0", Relation: NUMASame},
		{GPUDeviceID: "gpu-a", NetworkBDF: "0000:20:00.0", Relation: NUMADifferent},
		{GPUDeviceID: "gpu-a", NetworkBDF: "0000:30:00.0", Relation: NUMAUnknown},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v %v", got, err)
	}
	for _, node := range []*int{&one, nil, &unknown} {
		network.RDMADevices[0].PCI.NUMANode = node
		if got, err := relateGPUNetworkNUMA(network, gpus); err == nil || got != nil {
			t.Fatalf("accepted conflicting PCI: %+v %v", got, err)
		}
	}
	network.RDMADevices[0].PCI.NUMANode = &zero
	gpus[0].PCI.BDF = "0000:10:00.0"
	if got, err := relateGPUNetworkNUMA(network, gpus); err == nil || got != nil {
		t.Fatalf("accepted overlapping GPU and NIC: %+v %v", got, err)
	}
}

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

func hostRDMAFixture(t *testing.T) HostNetworkRoute {
	t.Helper()
	route := networkHostFixture(t)
	base := filepath.Join(route.SysfsRoot, "class/infiniband/mlx5_0")
	if err := os.WriteFile(filepath.Join(base, "node_guid"), []byte("0123:4567:89ab:cdef\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(base, "ports/1/counters"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "ports/1/counters/port_xmit_data"), []byte("100\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return route
}

func TestObserveHostRDMACountersBound(t *testing.T) {
	route := hostRDMAFixture(t)
	base := time.Now().UTC().Add(-time.Second)
	calls := 0
	var firstAt, secondAt, secondExpiry time.Time
	result, err := ObserveHostRDMACounters(context.Background(), route, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		calls++
		age := 5 * time.Second
		if calls == 2 {
			age = 2 * time.Second
		}
		r := freshNetworkHostReceipt(t, ctx, scope, base, 7, "lease-rv", age)
		at, expiry, ok := r.Window(scope, time.Now().UTC())
		if !ok {
			t.Fatal("invalid fixture receipt")
		}
		if calls == 1 {
			firstAt = at
		} else {
			secondAt, secondExpiry = at, expiry
		}
		return r, nil
	}, 100*time.Millisecond, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || result.Scope != route.Scope || !result.ExpiresAt.Equal(secondExpiry) ||
		result.TopologyBefore.StartedAt.Before(firstAt) || result.Counters.StartedAt.Before(result.TopologyBefore.FinishedAt) ||
		result.TopologyAfter.StartedAt.Before(result.Counters.FinishedAt) || secondAt.Before(result.TopologyAfter.FinishedAt) ||
		len(result.GPUs) != 3 || len(result.Relations) != 3 || len(result.Counters.Ports) != 2 {
		t.Fatalf("unbound result: %+v calls=%d", result, calls)
	}
	d := counterDelta(t, result.Counters.Ports[0], "port_xmit_data")
	if d.Delta == nil || *d.Delta != 0 || d.PerSecond == nil || *d.PerSecond != 0 {
		t.Fatal(d)
	}
	if result.TopologyBefore.RDMADevices[0].PCI.BDF != "0000:01:00.0" || route.GPUs[0].DeviceID != "gpu-2" {
		t.Fatal("incorrect binding or mutated route")
	}
}

func TestObserveHostRDMACountersRejectsLiveness(t *testing.T) {
	for _, tc := range []string{"invalid interval", "window too short", "foreign scope", "cached second", "sequence change", "lease change", "reader error", "cancel", "expired during wait"} {
		t.Run(tc, func(t *testing.T) {
			route := hostRDMAFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			base := time.Now().UTC().Add(-time.Second)
			var first hostidentity.HostLivenessReceipt
			calls := 0
			interval, window := 100*time.Millisecond, 5*time.Second
			if tc == "invalid interval" {
				interval = 99 * time.Millisecond
			}
			if tc == "window too short" {
				window = interval
			}
			result, err := ObserveHostRDMACounters(ctx, route, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
				calls++
				seq, lease, age := int64(7), "lease-rv", 3*time.Second
				if calls == 1 {
					if tc == "foreign scope" {
						scope.NodeUID = "foreign"
					}
					if tc == "expired during wait" {
						age = 50 * time.Millisecond
					}
				} else {
					switch tc {
					case "cached second":
						return first, nil
					case "sequence change":
						seq++
					case "lease change":
						lease = "different"
					case "reader error":
						return hostidentity.HostLivenessReceipt{}, errors.New("reader failed")
					}
				}
				r := freshNetworkHostReceipt(t, ctx, scope, base, seq, lease, age)
				if calls == 1 {
					first = r
					if tc == "cancel" {
						cancel()
					}
				}
				return r, nil
			}, interval, window)
			if err == nil || !reflect.DeepEqual(result, HostRDMAObservation{}) {
				t.Fatalf("accepted %s: %+v %v", tc, result, err)
			}
			if (tc == "invalid interval" || tc == "window too short") && calls != 0 {
				t.Fatal(calls)
			}
			if (tc == "foreign scope" || tc == "cancel" || tc == "expired during wait") && calls != 1 {
				t.Fatal(calls)
			}
		})
	}
}

func TestHostRDMARejectsTopologyChange(t *testing.T) {
	for _, tc := range []string{"NIC state", "NIC identity", "GPU NUMA", "GPU identity", "HCA identity", "port identity", "port state", "GID mapping", "counter GUID", "PCI identity"} {
		t.Run(tc, func(t *testing.T) {
			route := hostRDMAFixture(t)
			root, err := os.OpenRoot(route.SysfsRoot)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			ctx := context.Background()
			before, err := readHostRDMATopology(ctx, root, route.GPUs)
			if err != nil {
				t.Fatal(err)
			}
			a, err := readRDMACounterFrame(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			write := func(p, val string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(route.SysfsRoot, p), []byte(val+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			replace := func(p string) {
				t.Helper()
				absolute := filepath.Join(route.SysfsRoot, p)
				// Rename the original aside so its inode cannot be reused.
				if err := os.Rename(absolute, absolute+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.CopyFS(absolute, os.DirFS(absolute+".old")); err != nil {
					t.Fatal(err)
				}
			}
			hca := "devices/pci0000:00/0000:01:00.0/infiniband/mlx5_0"
			switch tc {
			case "NIC state":
				write("class/net/enp1s0/operstate", "down")
			case "NIC identity":
				replace("devices/virtual/net/lo")
			case "GPU NUMA":
				write("bus/pci/devices/0000:02:00.0/numa_node", "1")
			case "GPU identity":
				replace("devices/pci0000:00/0000:02:00.0")
			case "HCA identity":
				absolute := filepath.Join(route.SysfsRoot, hca)
				if err := os.Rename(absolute, absolute+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Join(absolute+".old", "device")); err != nil {
					t.Fatal(err)
				}
				if err := os.CopyFS(absolute, os.DirFS(absolute+".old")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("../..", filepath.Join(absolute, "device")); err != nil {
					t.Fatal(err)
				}
			case "port identity":
				replace(hca + "/ports/1")
				// Move archived port out of the enumerated ports namespace.
				if err := os.Rename(filepath.Join(route.SysfsRoot, hca+"/ports/1.old"), filepath.Join(route.SysfsRoot, "archived-port")); err != nil {
					t.Fatal(err)
				}
			case "port state":
				write("class/infiniband/mlx5_0/ports/1/state", "1: DOWN")
			case "GID mapping":
				write("class/infiniband/mlx5_0/ports/1/gid_attrs/ndevs/2", "lo")
			case "counter GUID":
				write("class/infiniband/mlx5_0/node_guid", "0123:4567:89ab:abcd")
			case "PCI identity": // Replace recorded identity without modifying live hardware fixtures.
				k := "bus/pci/devices/0000:01:00.0"
				id := before.identities[k]
				id.ino++
				before.identities[k] = id
			}
			b, err := readRDMACounterFrame(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			after, err := readHostRDMATopology(ctx, root, route.GPUs)
			if err != nil {
				t.Fatal(err)
			}
			_, counterErr := joinRDMACounterFrames(a, b)
			if err := validateHostRDMAJoin(before, a, b, after); err == nil && counterErr == nil {
				t.Fatalf("accepted %s", tc)
			}
		})
	}
}

// Independently test the topology-to-counter boundary. Both topology
// endpoints can be identical while a counter frame has the wrong identity.
func TestHostRDMARejectsMismatchedCounterFrame(t *testing.T) {
	for _, tc := range []string{"class presence", "HCA count", "HCA name", "HCA inode", "port count", "port inode", "port number", "metadata", "GUID"} {
		t.Run(tc, func(t *testing.T) {
			route := hostRDMAFixture(t)
			root, err := os.OpenRoot(route.SysfsRoot)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			ctx := context.Background()
			topology, err := readHostRDMATopology(ctx, root, route.GPUs)
			if err != nil {
				t.Fatal(err)
			}
			frame, err := readRDMACounterFrame(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			if !matchesHostRDMATopology(topology, frame) {
				t.Fatal("fixture mismatch")
			}
			switch tc {
			case "class presence":
				frame.classPresent = false
			case "HCA count":
				frame.hcas = nil
			case "HCA name":
				frame.hcas[0].name = "foreign"
			case "HCA inode":
				frame.hcas[0].id.ino++
			case "port count":
				frame.ports = frame.ports[:1]
			case "port inode":
				frame.ports[0].id.ino++
			case "port number":
				frame.ports[0].port++
			case "metadata":
				frame.ports[0].sample.State = "different"
			case "GUID":
				frame.ports[0].guid = "foreign"
			}
			// Compare matching topology endpoints against a wrong frame; this
			// must fail even without relying on the counter-to-counter join.
			if err := validateHostRDMAJoin(topology, frame, frame, topology); err == nil {
				t.Fatalf("accepted %s", tc)
			}
		})
	}
}

func TestObserveHostRDMACountersAbsentOrVirtual(t *testing.T) {
	for _, tc := range []string{"absent class", "empty class", "no direct HCA PCI"} {
		t.Run(tc, func(t *testing.T) {
			route := hostRDMAFixture(t)
			p := filepath.Join(route.SysfsRoot, "class/infiniband")
			switch tc {
			case "absent class":
				if err := os.RemoveAll(p); err != nil {
					t.Fatal(err)
				}
			case "empty class":
				if err := os.Remove(filepath.Join(p, "mlx5_0")); err != nil {
					t.Fatal(err)
				}
			case "no direct HCA PCI":
				if err := os.Remove(filepath.Join(p, "mlx5_0/device")); err != nil {
					t.Fatal(err)
				}
			}
			base := time.Now().UTC().Add(-time.Second)
			got, err := ObserveHostRDMACounters(context.Background(), route, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
				return freshNetworkHostReceipt(t, ctx, scope, base, 7, "lease-rv", 5*time.Second), nil
			}, 100*time.Millisecond, 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if tc == "no direct HCA PCI" {
				if got.TopologyBefore.RDMADevices[0].PCI != nil || len(got.Counters.Ports) != 2 {
					t.Fatal("invented direct PCI")
				}
			} else if got.Counters.RDMAClassPresent != (tc == "empty class") || got.Counters.Ports == nil || len(got.Counters.Ports) != 0 ||
				got.TopologyBefore.RDMAClassPresent != got.Counters.RDMAClassPresent {
				t.Fatalf("lost class evidence: %+v", got)
			}
		})
	}
}

package observation

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func networkFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	mkdir := func(p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, p), 0700); err != nil {
			t.Fatal(err)
		}
	}
	link := func(p, target string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(root, p)); err != nil {
			t.Fatal(err)
		}
	}
	const device = "devices/pci0000:00/0000:01:00.0"
	for _, p := range []string{"class/net", "class/infiniband", "bus/pci/devices", device + "/net/enp1s0", device + "/infiniband/mlx5_0/ports/1/gid_attrs/ndevs", device + "/infiniband/mlx5_0/ports/2", "devices/virtual/net/lo"} {
		mkdir(p)
	}
	link("class/net/enp1s0", "../../"+device+"/net/enp1s0")
	link("class/net/lo", "../../devices/virtual/net/lo")
	link("class/infiniband/mlx5_0", "../../"+device+"/infiniband/mlx5_0")
	link("bus/pci/devices/0000:01:00.0", "../../../"+device)
	link(device+"/net/enp1s0/device", "../..")
	link(device+"/infiniband/mlx5_0/device", "../..")
	for p, v := range map[string]string{
		device + "/numa_node":                                    "0\n",
		device + "/net/enp1s0/ifindex":                           "2\n",
		device + "/net/enp1s0/operstate":                         "up\n",
		"devices/virtual/net/lo/ifindex":                         "1\n",
		"devices/virtual/net/lo/operstate":                       "unknown\n",
		device + "/infiniband/mlx5_0/ports/1/state":              "4: ACTIVE\n",
		device + "/infiniband/mlx5_0/ports/1/phys_state":         "5: LinkUp\n",
		device + "/infiniband/mlx5_0/ports/1/link_layer":         "Ethernet\n",
		device + "/infiniband/mlx5_0/ports/1/rate":               "400 Gb/sec (4X NDR)\n",
		device + "/infiniband/mlx5_0/ports/1/gid_attrs/ndevs/10": "enp1s0\n",
		device + "/infiniband/mlx5_0/ports/1/gid_attrs/ndevs/2":  "enp1s0\n",
		device + "/infiniband/mlx5_0/ports/2/state":              "1: DOWN\n",
		device + "/infiniband/mlx5_0/ports/2/phys_state":         "3: Disabled\n",
		device + "/infiniband/mlx5_0/ports/2/link_layer":         "InfiniBand\n",
		device + "/infiniband/mlx5_0/ports/2/rate":               "0 Gb/sec\n",
	} {
		if err := os.WriteFile(filepath.Join(root, p), []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestCollectNetworkSysfsPositiveFacts(t *testing.T) {
	root := networkFixture(t)
	before := time.Now()
	got, err := CollectNetworkSysfs(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if got.StartedAt.Before(before) || got.FinishedAt.Before(got.StartedAt) || got.FinishedAt.After(time.Now()) || !got.RDMAClassPresent {
		t.Fatalf("invalid window/class: %+v", got)
	}
	if len(got.Interfaces) != 2 || got.Interfaces[0].Name != "enp1s0" || got.Interfaces[1].Name != "lo" || got.Interfaces[1].PCI != nil {
		t.Fatalf("interfaces: %+v", got.Interfaces)
	}
	nic := got.Interfaces[0]
	if nic.IfIndex != 2 || nic.OperState != "up" || nic.PCI == nil || nic.PCI.BDF != "0000:01:00.0" || nic.PCI.NUMANode == nil || *nic.PCI.NUMANode != 0 {
		t.Fatalf("NIC: %+v", nic)
	}
	if len(got.RDMADevices) != 1 {
		t.Fatal(got.RDMADevices)
	}
	hca := got.RDMADevices[0]
	if hca.Name != "mlx5_0" || !reflect.DeepEqual(hca.PCI, nic.PCI) || len(hca.Ports) != 2 {
		t.Fatalf("HCA: %+v", hca)
	}
	p := hca.Ports[0]
	if p.Number != 1 || p.State != "4: ACTIVE" || p.PhysicalState != "5: LinkUp" || p.LinkLayer != "Ethernet" || p.Rate != "400 Gb/sec (4X NDR)" || !p.GIDNetdevsPresent || !reflect.DeepEqual(p.GIDNetdevs, []NetworkGIDNetdev{{Index: 2, Name: "enp1s0"}, {Index: 10, Name: "enp1s0"}}) {
		t.Fatalf("port: %+v", p)
	}
	if hca.Ports[1].Rate != "0 Gb/sec" || hca.Ports[1].GIDNetdevsPresent {
		t.Fatalf("down port: %+v", hca.Ports[1])
	}
}

func TestCollectNetworkSysfsAbsenceAndNUMAUnknown(t *testing.T) {
	root := networkFixture(t)
	path := filepath.Join(root, "bus/pci/devices/0000:01:00.0/numa_node")
	for _, value := range []string{"-1\n", ""} {
		if value == "" {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := CollectNetworkSysfs(context.Background(), root)
		if err != nil {
			t.Fatal(err)
		}
		numa := got.Interfaces[0].PCI.NUMANode
		if value == "" && numa != nil || value != "" && (numa == nil || *numa != -1) {
			t.Fatalf("wrong NUMA: %v", numa)
		}
	}
	if err := os.RemoveAll(filepath.Join(root, "class/infiniband")); err != nil {
		t.Fatal(err)
	}
	got, err := CollectNetworkSysfs(context.Background(), root)
	if err != nil || got.RDMAClassPresent || len(got.RDMADevices) != 0 {
		t.Fatalf("absent class: %+v, %v", got, err)
	}
	if err := os.Mkdir(filepath.Join(root, "class/infiniband"), 0700); err != nil {
		t.Fatal(err)
	}
	got, err = CollectNetworkSysfs(context.Background(), root)
	if err != nil || !got.RDMAClassPresent || len(got.RDMADevices) != 0 {
		t.Fatalf("empty class: %+v, %v", got, err)
	}
}

func TestCollectNetworkSysfsRejectsUnprovenFrame(t *testing.T) {
	const device = "devices/pci0000:00/0000:01:00.0"
	cases := []struct {
		name, path, content string
		remove              bool
	}{
		{"invalid index", device + "/net/enp1s0/ifindex", "0\n", false},
		{"duplicate index", device + "/net/enp1s0/ifindex", "1\n", false},
		{"missing required state", device + "/net/enp1s0/operstate", "", true},
		{"bad numa", device + "/numa_node", "-2\n", false},
		{"oversized rate", device + "/infiniband/mlx5_0/ports/1/rate", strings.Repeat("x", 257), false},
		{"multiline state", device + "/infiniband/mlx5_0/ports/1/state", "4: ACTIVE\n1: DOWN\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := networkFixture(t)
			p := filepath.Join(root, tc.path)
			var err error
			if tc.remove {
				err = os.Remove(p)
			} else {
				err = os.WriteFile(p, []byte(tc.content), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := CollectNetworkSysfs(context.Background(), root)
			if err == nil || !reflect.DeepEqual(got, NetworkSnapshot{}) {
				t.Fatalf("accepted invalid frame: %+v %v", got, err)
			}
		})
	}
	t.Run("outside root symlink", func(t *testing.T) {
		root := networkFixture(t)
		p := filepath.Join(root, "class/net/lo")
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), p); err != nil {
			t.Fatal(err)
		}
		got, err := CollectNetworkSysfs(context.Background(), root)
		if err == nil || !reflect.DeepEqual(got, NetworkSnapshot{}) {
			t.Fatalf("accepted invalid frame: %+v %v", got, err)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		got, err := CollectNetworkSysfs(ctx, networkFixture(t))
		if err == nil || !reflect.DeepEqual(got, NetworkSnapshot{}) {
			t.Fatalf("accepted invalid frame: %+v %v", got, err)
		}
	})
}

func TestCollectNetworkSysfsPCIIdentityNotNameGuess(t *testing.T) {
	root := networkFixture(t)
	// The class device still points to its original, real directory.
	// A different directory bearing the same BDF name is not that PCI device.
	p := filepath.Join(root, "bus/pci/devices/0000:01:00.0")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0700); err != nil {
		t.Fatal(err)
	}
	got, err := CollectNetworkSysfs(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if got.Interfaces[0].PCI != nil || got.RDMADevices[0].PCI != nil {
		t.Fatalf("guessed PCI relationship: %+v", got)
	}
}

func TestCollectNetworkSysfsRejectsOversizedMembership(t *testing.T) {
	root := networkFixture(t)
	for i := 0; i < 511; i++ {
		if err := os.Mkdir(filepath.Join(root, "class/net", fmt.Sprintf("v%d", i)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	got, err := CollectNetworkSysfs(context.Background(), root)
	if err == nil || !strings.Contains(err.Error(), "directory limit exceeded") || !reflect.DeepEqual(got, NetworkSnapshot{}) {
		t.Fatalf("oversized frame: %+v %v", got, err)
	}
}

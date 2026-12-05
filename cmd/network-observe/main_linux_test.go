package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/observation"
)

func TestRunObservation(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "class/net/lo")
	if err := os.MkdirAll(p, 0700); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{"ifindex": "1\n", "operstate": "unknown\n"} {
		if err := os.WriteFile(filepath.Join(p, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if err := run(context.Background(), []string{"-sysfs-root", root}, &out); err != nil {
		t.Fatal(err)
	}
	var snapshot observation.NetworkSnapshot
	if err := json.Unmarshal(out.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Source != "linux-sysfs" || len(snapshot.Interfaces) != 1 || snapshot.Interfaces[0].Name != "lo" || snapshot.RDMAClassPresent || snapshot.RDMADevices == nil {
		t.Fatalf("unexpected frame: %+v", snapshot)
	}
	out.Reset()
	if err := run(context.Background(), []string{"-sysfs-root", filepath.Join(root, "missing")}, &out); err == nil || out.Len() != 0 {
		t.Fatalf("failed frame: %q %v", out.String(), err)
	}
	for _, arg := range []string{"--help", "--version"} {
		out.Reset()
		if err := run(context.Background(), []string{arg}, &out); err != nil || !strings.Contains(out.String(), "network-observe") {
			t.Fatalf("%s: %q %v", arg, out.String(), err)
		}
	}
}

func TestRunRDMACounterWindow(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "class/infiniband/rdma0")
	p := filepath.Join(base, "ports/1/counters")
	if err := os.MkdirAll(p, 0700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"node_guid":     "0123:4567:89ab:cdef\n",
		"ports/1/state": "4: ACTIVE\n", "ports/1/phys_state": "5: LinkUp\n", "ports/1/link_layer": "Ethernet\n", "ports/1/rate": "400 Gb/sec\n",
		"ports/1/counters/port_xmit_data": "9007199254740993\n",
	} {
		if err := os.WriteFile(filepath.Join(base, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if err := run(context.Background(), []string{"-sysfs-root", root, "-rdma-interval", "100ms"}, &out); err != nil {
		t.Fatal(err)
	}
	var window observation.RDMACounterWindow
	if err := json.Unmarshal(out.Bytes(), &window); err != nil {
		t.Fatal(err)
	}
	if window.Source != "linux-sysfs-rdma-counters" || len(window.Ports) != 1 || !strings.Contains(out.String(), `"raw_value":"9007199254740993"`) {
		t.Fatalf("unexpected JSON: %s", out.String())
	}
	out.Reset()
	if err := run(context.Background(), []string{"-sysfs-root", root, "-rdma-interval", "99ms"}, &out); err == nil || out.Len() != 0 {
		t.Fatalf("invalid interval: %q %v", out.String(), err)
	}
	out.Reset()
	if err := os.WriteFile(filepath.Join(p, "port_xmit_data"), []byte("invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), []string{"-sysfs-root", root, "-rdma-interval", "100ms"}, &out); err == nil || out.Len() != 0 {
		t.Fatalf("invalid source: %q %v", out.String(), err)
	}
}

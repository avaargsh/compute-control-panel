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

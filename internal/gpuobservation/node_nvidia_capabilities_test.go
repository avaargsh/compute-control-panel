package gpuobservation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The reader and executable fixtures exercise the real collector boundary,
// not Kubernetes credentials or physical NVIDIA hardware.
func TestCollectNodeNVIDIACapabilities(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	for _, name := range []string{"stable", "legacy", "node_replaced", "revision_drift", "node_deleting", "after_denied", "metadata_replaced", "memory_mismatch", "cancel_after", "invalid_ttl", "invalid_expected"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			probe, smi := filepath.Join(dir, "probe"), filepath.Join(dir, "smi")
			native := mxUUID + ",68719476736,0,N/A,N/A,N/A,N/A\n"
			memory := mxUUID + ",65536,0\n"
			metadata := metadataRow
			if name == "metadata_replaced" {
				metadata = strings.Replace(metadata, mxUUID, mxUUID2, 1)
			}
			if name == "memory_mismatch" {
				memory = mxUUID + ",65534,0\n"
			}
			for _, f := range []struct{ path, script string }{
				{probe, "printf 'nvml\\n' >> \"$0.events\"\nprintf '%s' '" + native + "'"},
				{smi, "case \"$1\" in\n--query-gpu=uuid,memory.total,memory.used) printf 'memory\\n' >> \"$0.events\"; printf '%s' '" + memory + "';;\n--query-gpu=uuid,pci.bus_id,name,driver_version) printf 'metadata\\n' >> \"$0.events\"; printf '%s' '" + metadata + "';;\n*) exit 2;;\nesac"},
			} {
				if err := os.WriteFile(f.path, []byte("#!/bin/sh\n"+f.script+"\n"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reads := 0
			read := func(ctx context.Context, path string, out any) error {
				reads++
				if path != "/api/v1/nodes/node-a" {
					t.Fatalf("unexpected path %q", path)
				}
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("unbounded reader")
				}
				n := identityNode{APIVersion: "v1", Kind: "Node", Metadata: identityMetadata{Name: "node-a", UID: "uid-a", ResourceVersion: "rv-a"}}
				if reads == 1 {
					if _, err := os.Stat(probe + ".events"); !os.IsNotExist(err) {
						t.Fatal("native collection preceded Node read")
					}
				} else {
					p, err := os.ReadFile(probe + ".events")
					if err != nil || string(p) != "nvml\n" {
						t.Fatalf("native collection outside bracket: %q %v", p, err)
					}
					s, err := os.ReadFile(smi + ".events")
					want := "memory\nmetadata\n"
					if name == "legacy" {
						want = "memory\n"
					}
					if err != nil || string(s) != want {
						t.Fatalf("SMI collection outside bracket: %q %v", s, err)
					}
					switch name {
					case "node_replaced":
						n.Metadata.UID = "uid-b"
					case "revision_drift":
						n.Metadata.ResourceVersion = "rv-b"
					case "node_deleting":
						stamp := "2026-12-09T00:00:00Z"
						n.Metadata.DeletionTimestamp = &stamp
					case "after_denied":
						return errors.New("fixture denied")
					case "cancel_after":
						cancel()
					}
				}
				*out.(*identityNode) = n
				return nil
			}
			if name == "legacy" {
				got, err := CollectNodeNVIDIAComparison(ctx, read, "node-a", "uid-a", probe, smi, []string{mxUUID})
				if err != nil || reads != 2 || got.NodeUID != "uid-a" || len(got.Comparison.NVML.Devices) != 1 {
					t.Fatalf("legacy changed: %+v %v", got, err)
				}
				return
			}
			ttl := 5 * time.Second
			expected := []string{mxUUID}
			if name == "invalid_ttl" {
				ttl = time.Minute
			}
			if name == "invalid_expected" {
				expected = []string{mxUUID, mxUUID}
			}
			got, err := CollectNodeNVIDIACapabilities(ctx, read, "node-a", "uid-a", probe, smi, expected, ttl)
			if name != "stable" {
				if err == nil || !reflect.DeepEqual(got, NodeNVIDIACapabilityObservation{}) {
					t.Fatalf("partial or invalid observation: %+v %v", got, err)
				}
				if (name == "invalid_ttl" || name == "invalid_expected") && reads != 0 {
					t.Fatal("invalid config reached Node reader")
				}
				if (name == "metadata_replaced" || name == "memory_mismatch") && reads != 1 {
					t.Fatal("failed native collection reached second read")
				}
				if name == "cancel_after" && !errors.Is(err, context.Canceled) {
					t.Fatalf("lost cancellation: %v", err)
				}
				return
			}
			if err != nil || reads != 2 || got.NodeName != "node-a" || got.NodeUID != "uid-a" || got.NodeResourceVersion != "rv-a" || !got.ExpiresAt.Equal(got.StartedAt.Add(ttl)) || got.FinishedAt.Before(got.Metadata.FinishedAt) || got.Metadata.StartedAt.Before(got.NVML.FinishedAt) || got.NVML.StartedAt.Before(got.StartedAt) || len(got.NVML.Devices) != 1 || len(got.Metadata.Devices) != 1 {
				t.Fatalf("invalid bracket: %+v %v", got, err)
			}
			nv, md := got.NVML.Devices[0], got.Metadata.Devices[0]
			if nv.Identity == nil || md.Identity == nil || *nv.Identity != *md.Identity || nv.TotalMemoryBytes == nil || *nv.TotalMemoryBytes != 1<<36 || md.TotalMemoryBytes != nil || md.PCIBDF != "0000:af:00.0" || md.DriverVersion != "550.54.15" || nv.Model != "" || got.NVML.Authority != "UNSIGNED_LOCAL" || got.Metadata.Authority != "UNSIGNED_LOCAL" || got.NVML.Source != "nvml" || got.Metadata.Source != "nvidia-smi/metadata" {
				t.Fatalf("source semantics lost: %+v %+v", nv, md)
			}
		})
	}
}

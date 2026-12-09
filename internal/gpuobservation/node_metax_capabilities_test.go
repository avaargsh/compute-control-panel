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

// Synthetic subprocess and API reader fixtures, not hardware or cluster evidence.
func TestCollectNodeMetaXCapabilities(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	for _, name := range []string{"stable", "missing", "replacement", "extra", "function_changed", "node_replaced", "revision_drift", "node_deleting", "after_denied", "cancel_after", "invalid_binding", "duplicate_binding", "missing_binding", "invalid_ttl"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "mx-smi")
			pf := "GPU#100 MXC500 PF 0000:03:00.0 Available\n"
			vf := "GPU#0 MXC500 VF 0000:03:00.1 Available (UUID: " + mxUUID + ")\n"
			raw := "mx-smi version: 2.3.1\n" + pf + vf
			want := []MetaXDeviceBinding{{PCIBDF: "0000:03:00.0", Function: "PF"}, {PCIBDF: "0000:03:00.1", Function: "VF", UUID: mxUUID}}
			ttl := 5 * time.Second
			switch name {
			case "missing":
				raw = "mx-smi version: 2.3.1\n" + vf
			case "replacement":
				raw = strings.Replace(raw, mxUUID, mxUUID2, 1)
			case "extra":
				raw += "GPU#1 MXC500 VF 0000:03:00.2 Available (UUID: " + mxUUID2 + ")\n"
			case "function_changed":
				raw = strings.Replace(raw, "MXC500 VF", "MXC500", 1)
			case "invalid_binding":
				want[1].UUID = ""
			case "duplicate_binding":
				want = append(want, want[0])
			case "missing_binding":
				want = nil
			case "invalid_ttl":
				ttl = time.Minute
			}
			script := "#!/bin/sh\ntest \"$#\" = 1 && test \"$1\" = '-L' || exit 2\n: > \"$0.collected\"\nprintf '%s' '" + raw + "'\n"
			if err := os.WriteFile(path, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reads := 0
			read := func(ctx context.Context, target string, out any) error {
				reads++
				if target != "/api/v1/nodes/node-a" {
					t.Fatalf("unexpected read %s", target)
				}
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("unbounded API reader")
				}
				n := identityNode{APIVersion: "v1", Kind: "Node", Metadata: identityMetadata{Name: "node-a", UID: "uid-a", ResourceVersion: "rv-a"}}
				_, err := os.Stat(path + ".collected")
				if reads == 1 && !os.IsNotExist(err) || reads == 2 && err != nil {
					t.Fatal("collector outside Node bracket")
				}
				if reads == 2 {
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
			got, err := CollectNodeMetaXCapabilities(ctx, read, "node-a", "uid-a", path, want, ttl)
			if name == "stable" {
				if err != nil || reads != 2 || got.NodeUID != "uid-a" || got.NodeResourceVersion != "rv-a" || !got.ExpiresAt.Equal(got.StartedAt.Add(ttl)) || got.Capabilities.StartedAt.Before(got.StartedAt) || got.FinishedAt.Before(got.Capabilities.FinishedAt) || len(got.Capabilities.Devices) != 2 || got.Capabilities.Authority != "UNSIGNED_LOCAL" || got.Capabilities.Devices[1].Identity != nil || got.Capabilities.Devices[0].TotalMemoryBytes != nil {
					t.Fatalf("invalid capability bracket: %+v %v", got, err)
				}
				return
			}
			if err == nil || !reflect.DeepEqual(got, NodeMetaXCapabilityObservation{}) {
				t.Fatalf("partial/invalid observation: %+v %v", got, err)
			}
			wantReads, stage := 2, FailureIdentityAfter
			switch name {
			case "invalid_binding", "duplicate_binding", "missing_binding", "invalid_ttl":
				wantReads, stage = 0, FailureLocalConfig
			case "missing", "replacement", "extra", "function_changed":
				wantReads, stage = 1, FailureConflict
			case "revision_drift":
				stage = FailureConflict
			}
			code, _ := PublicFailure(err)
			if reads != wantReads || code != string(stage) {
				t.Fatalf("reads=%d want=%d stage=%s want=%s", reads, wantReads, code, stage)
			}
			if name == "cancel_after" && !errors.Is(err, context.Canceled) {
				t.Fatalf("lost cancellation: %v", err)
			}
		})
	}
}

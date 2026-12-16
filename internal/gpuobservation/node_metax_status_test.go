package gpuobservation

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Synthetic fixtures exercise actual subprocess order and both Node reads.
// BDF joins are local correlations, not independently proven hardware identity.
func TestCollectNodeMetaXCapabilitiesWithStatus(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	for _, name := range []string{"stable", "status_bdf_changed", "status_version_changed", "status_failed", "list_uuid_changed", "list_model_changed", "list_index_changed", "list_version_changed", "node_revision_changed", "cancel_after_status"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "mx-smi")
			row := "GPU#0 MXC500 0000:08:00.0 Available (UUID: " + mxUUID + ")\n"
			first := "mx-smi version: 2.3.1\n" + row
			last, status := first, statusFixture("2.3.1")
			statusExit := ""
			switch name {
			case "status_bdf_changed":
				status = strings.Replace(status, "08:00.0", "09:00.0", 1)
			case "status_version_changed":
				status = statusFixture("2.2.6")
			case "status_failed":
				statusExit = "exit 3\n"
			case "list_uuid_changed":
				last = strings.Replace(last, mxUUID, mxUUID2, 1)
			case "list_model_changed":
				last = strings.Replace(last, "MXC500", "MXN260", 1)
			case "list_index_changed":
				last = strings.Replace(last, "GPU#0", "GPU#9", 1)
			case "list_version_changed":
				last = strings.Replace(last, "2.3.1", "2.2.6", 1)
			}
			script := "#!/bin/sh\nset -eu\nif [ \"$#\" = 1 ] && [ \"$1\" = -L ]; then\n  if [ -f \"$0.status\" ]; then\n    printf 'list-after\\n' >> \"$0.trace\"\n    printf '%s' '" + last + "'\n  else\n    printf 'list-before\\n' >> \"$0.trace\"\n    printf '%s' '" + first + "'\n  fi\nelif [ \"$#\" = 0 ]; then\n  printf 'status\\n' >> \"$0.trace\"\n  : > \"$0.status\"\n  printf '%s' '" + status + "'\n" + statusExit + "else exit 2; fi\n"
			if err := os.WriteFile(path, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reads := 0
			read := func(_ context.Context, target string, out any) error {
				reads++
				if target != "/api/v1/nodes/node-a" {
					t.Fatalf("unexpected target %s", target)
				}
				trace, err := os.ReadFile(path + ".trace")
				if reads == 1 && !os.IsNotExist(err) || reads == 2 && string(trace) != "list-before\nstatus\nlist-after\n" {
					t.Fatalf("invalid bracket order %q %v", trace, err)
				}
				n := identityNode{APIVersion: "v1", Kind: "Node", Metadata: identityMetadata{Name: "node-a", UID: "uid-a", ResourceVersion: "rv-a"}}
				if reads == 2 && name == "node_revision_changed" {
					n.Metadata.ResourceVersion = "rv-b"
				}
				if reads == 2 && name == "cancel_after_status" {
					cancel()
				}
				*out.(*identityNode) = n
				return nil
			}
			got, err := CollectNodeMetaXCapabilitiesWithStatus(ctx, read, "node-a", "uid-a", path, []MetaXDeviceBinding{{PCIBDF: "0000:08:00.0", Function: "UNKNOWN", UUID: mxUUID}}, 5*time.Second)
			if name == "stable" || name == "list_index_changed" {
				if err != nil || reads != 2 || got.Status == nil || got.ListConfirmation == nil || len(got.Status.Devices) != 1 || got.Status.Devices[0].TotalBytes != 65536<<20 || got.Status.DriverVersion != "2.16.0" || got.Status.MACAVersion != "3.0.0.8" || got.Capabilities.Devices[0].TotalMemoryBytes != nil || got.Status.StartedAt.Before(got.Capabilities.FinishedAt) || got.ListConfirmation.StartedAt.Before(got.Status.FinishedAt) || got.FinishedAt.Before(got.ListConfirmation.FinishedAt) || !got.ExpiresAt.Equal(got.StartedAt.Add(5*time.Second)) {
					t.Fatalf("invalid association: %+v %v", got, err)
				}
				return
			}
			if err == nil || !reflect.DeepEqual(got, NodeMetaXCapabilityObservation{}) {
				t.Fatalf("partial/mismatched association: %+v %v", got, err)
			}
			wantReads, stage := 1, FailureConflict
			if name == "status_failed" {
				stage = FailureMetaXSMI
			}
			if name == "node_revision_changed" {
				wantReads = 2
			}
			if name == "cancel_after_status" {
				wantReads = 2
				stage = FailureIdentityAfter
			}
			code, _ := PublicFailure(err)
			if reads != wantReads || code != string(stage) {
				t.Fatalf("reads %d want %d code %s want %s: %v", reads, wantReads, code, stage, err)
			}
		})
	}
}

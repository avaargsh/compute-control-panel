package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

// Synthetic CLI rows modeled on documented formats, not captured GPU evidence.
const metaxCLIList = "mx-smi version: 2.3.1\nGPU#100 MXC500 PF 0000:03:00.0 Available\nGPU#0 MXC500 VF 0000:03:00.1 Available (UUID: GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb)\n"

type metaxShortWriter struct{}

func (metaxShortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestRunMetaXCapabilityObservation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	for _, name := range []string{"success", "unsupported_version", "duplicate", "nonzero_exit", "stderr", "relative_path", "canceled", "short_write"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			raw, suffix := metaxCLIList, ""
			switch name {
			case "unsupported_version":
				raw = strings.Replace(raw, "2.3.1", "9.9.9", 1)
			case "duplicate":
				raw += "GPU#1 MXC500 VF 0000:03:00.1 Available (UUID: GPU-cccccccc-0000-1111-2222-bbbbbbbbbbbb)\n"
			case "nonzero_exit":
				suffix = "exit 3\n"
			case "stderr":
				suffix = "echo fixture-warning >&2\n"
			}
			path := filepath.Join(t.TempDir(), "mx-smi")
			script := "#!/bin/sh\ntest \"$#\" = 1 && test \"$1\" = '-L' || exit 2\nprintf '%s' '" + raw + "'\n" + suffix
			if err := os.WriteFile(path, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			if name == "relative_path" {
				path = "mx-smi"
			}
			if name == "canceled" {
				cancel()
			}
			var buf bytes.Buffer
			var out io.Writer = &buf
			if name == "short_write" {
				out = metaxShortWriter{}
			}
			err := runMetaXCapabilityObservation(ctx, out, path, "fixture-build")
			if name == "short_write" {
				if !errors.Is(err, io.ErrShortWrite) {
					t.Fatalf("short write not reported: %v", err)
				}
				return
			}
			if name != "success" {
				if err == nil || buf.Len() != 0 {
					t.Fatalf("failed observation published: %q %v", buf.String(), err)
				}
				if name == "canceled" {
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("lost cancellation: %v", err)
					}
				} else if code, hint := gpuobservation.PublicFailure(err); code != "GPU_METAX_SMI_FAILED" || !strings.Contains(hint, "mx-smi") {
					t.Fatalf("unexpected diagnostic %s %s", code, hint)
				}
				return
			}
			var report struct {
				Schema               string                                          `json:"schema"`
				Build                string                                          `json:"build"`
				Observation          gpuobservation.AcceleratorCapabilityObservation `json:"capabilities"`
				APINodePinned        *bool                                           `json:"api_node_pinned"`
				LocalHostAttested    *bool                                           `json:"local_host_attested"`
				HardwareVerified     *bool                                           `json:"hardware_verified"`
				Signed               *bool                                           `json:"signed"`
				CapacityAuthority    *bool                                           `json:"capacity_authority"`
				CompletenessVerified *bool                                           `json:"inventory_completeness_verified"`
			}
			if err != nil || json.Unmarshal(buf.Bytes(), &report) != nil || report.Schema != "ccp.metax-capabilities.v0" || report.Build != "fixture-build" {
				t.Fatalf("invalid report: %s %v", buf.String(), err)
			}
			for _, value := range []*bool{report.APINodePinned, report.LocalHostAttested, report.HardwareVerified, report.Signed, report.CapacityAuthority, report.CompletenessVerified} {
				if value == nil || *value {
					t.Fatalf("invented authority: %s", buf.String())
				}
			}
			o := report.Observation
			if o.Schema != gpuobservation.CapabilityObservationV0 || o.Authority != "UNSIGNED_LOCAL" || o.Vendor != "metax" || o.SourceVersion != "2.3.1" || len(o.Devices) != 2 || !o.ExpiresAt.After(o.FinishedAt) {
				t.Fatalf("wrong projection: %+v", o)
			}
			vf, pf := o.Devices[0], o.Devices[1]
			if vf.Identity == nil || vf.Identity.Vendor != "metax" || vf.Function != "VF" || vf.Model != "MXC500" || pf.Function != "PF" || pf.Identity != nil || vf.TotalMemoryBytes != nil || pf.TotalMemoryBytes != nil {
				t.Fatalf("inferred or lost device information: %+v", o.Devices)
			}
		})
	}
}

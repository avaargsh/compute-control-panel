package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

// Exercise actual command dispatch without a real MetaX device.
func TestMetaXObservationCLI(t *testing.T) {
	for _, name := range []string{"stable", "unsupported_version", "invalid_flag"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "mx-smi")
			raw := metaxCLIList
			if name == "unsupported_version" {
				raw = strings.Replace(raw, "2.3.1", "9.9.9", 1)
			}
			script := "#!/bin/sh\ntest \"$#\" = 1 && test \"$1\" = '-L' || exit 2\nprintf '%s' '" + raw + "'\n"
			if err := os.WriteFile(path, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			args := []string{"--observe-metax"}
			if name == "invalid_flag" {
				args = append(args, "--html")
			}
			stdout, stderr, code := runCLI(t, args, "CCP_METAX_SMI="+path)
			if name == "stable" {
				var report struct {
					Schema       string                                          `json:"schema"`
					Capabilities gpuobservation.AcceleratorCapabilityObservation `json:"capabilities"`
					Verified     *bool                                           `json:"hardware_verified"`
				}
				if code != 0 || stderr != "" || json.Unmarshal([]byte(stdout), &report) != nil || report.Schema != "ccp.metax-capabilities.v0" || report.Verified == nil || *report.Verified || report.Capabilities.Vendor != "metax" || len(report.Capabilities.Devices) != 2 {
					t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
				}
				return
			}
			wantCode, diagnostic := 1, "reason_code=GPU_METAX_SMI_FAILED"
			if name == "invalid_flag" {
				wantCode, diagnostic = 2, "unsupported arguments"
			}
			if code != wantCode || stdout != "" || !strings.Contains(stderr, diagnostic) || strings.Contains(stderr, path) || strings.Contains(stderr, "control plane listening") {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
		})
	}
}

package main

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

// Synthetic status table uses the published 2.3.1 layout. No physical device.
func TestNodeMetaXStatusCLI(t *testing.T) {
	const uuid = "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"
	for _, name := range []string{"stable", "status_bdf_mismatch", "confirmation_changed"} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/v1/nodes/node" || r.Header.Get("Authorization") != "Bearer fixture-token" {
					t.Error("unexpected method, target or credential")
					w.WriteHeader(http.StatusForbidden)
					return
				}
				fmt.Fprint(w, `{"apiVersion":"v1","kind":"Node","metadata":{"name":"node","uid":"node-uid","resourceVersion":"rv-1"}}`)
			}))
			defer srv.Close()
			dir := t.TempDir()
			write := func(name, contents string, mode os.FileMode) string {
				p := filepath.Join(dir, name)
				if err := os.WriteFile(p, []byte(contents), mode); err != nil {
					t.Fatal(err)
				}
				return p
			}
			ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
			first := "mx-smi version: 2.3.1\nGPU#0 MXC500 0000:08:00.0 Available (UUID: " + uuid + ")\n"
			last := first
			status := "mx-smi version: 2.3.1\n=================== MetaX System Management Interface Log ===================\nTimestamp : fixture\nAttached GPUs : 1\n+----+\n| MX-SMI 2.3.1 Kernel Mode Driver Version: 2.16.0 |\n| MACA Version: 3.0.0.8 BIOS Version: 1.26.1.0 |\n+----+\n| Board Name | GPU Persist-M | Bus-id | GPU-Util sGPU-M |\n| Pwr:Usage/Cap | Temp Perf | Memory-Usage | GPU-State |\n|====+====+====+====|\n| 0 MetaX C500 | 0 N/A | 0000:08:00.0 | 0% Disabled |\n| 78W / 350W | 36C N/A | 858/65536 MiB | Available |\n+----+\n| Process: |\n"
			if name == "status_bdf_mismatch" {
				status = strings.Replace(status, "08:00.0", "09:00.0", 1)
			}
			if name == "confirmation_changed" {
				last = strings.Replace(last, uuid, "GPU-cccccccc-0000-1111-2222-bbbbbbbbbbbb", 1)
			}
			smi := write("mx-smi", "#!/bin/sh\nset -eu\nif [ \"$#\" = 0 ]; then\n : > \"$0.status\"\n printf '%s' '"+status+"'\nelif [ \"$#\" = 1 ] && [ \"$1\" = '-L' ]; then\n if [ -f \"$0.status\" ]; then\n  printf '%s' '"+last+"'\n else\n  printf '%s' '"+first+"'\n fi\nelse exit 2; fi\n", 0700)
			stdout, stderr, code := runCLI(t, []string{"--observe-node-metax", "--status"},
				"CCP_GPU_API_SERVER="+srv.URL,
				"CCP_GPU_API_CA_FILE="+write("ca.pem", string(ca), 0600),
				"CCP_GPU_API_TOKEN_FILE="+write("token", "fixture-token", 0600),
				"CCP_GPU_NODE_NAME=node", "CCP_GPU_NODE_UID=node-uid",
				"CCP_METAX_SMI="+smi, "CCP_METAX_EXPECTED_BINDINGS=0000:08:00.0,UNKNOWN,"+uuid)
			if name == "stable" {
				var report struct {
					Schema      string                                         `json:"schema"`
					Observation gpuobservation.NodeMetaXCapabilityObservation `json:"node_capabilities"`
					Verified    *bool                                          `json:"hardware_verified"`
				}
				if code != 0 || stderr != "" || calls.Load() != 2 || json.Unmarshal([]byte(stdout), &report) != nil || report.Schema != "ccp.node-metax-capabilities.v0" || report.Verified == nil || *report.Verified || report.Observation.Status == nil || report.Observation.ListConfirmation == nil || len(report.Observation.Status.Devices) != 1 || report.Observation.Status.Devices[0].TotalBytes != 65536<<20 || report.Observation.Status.DriverVersion != "2.16.0" || report.Observation.Status.MACAVersion != "3.0.0.8" {
					t.Fatalf("exit=%d stdout=%q stderr=%q reads=%d", code, stdout, stderr, calls.Load())
				}
				return
			}
			if code != 1 || stdout != "" || calls.Load() != 1 || !strings.Contains(stderr, "reason_code=GPU_IDENTITY_CONFLICT") || strings.Contains(stderr, "fixture-token") || strings.Contains(stderr, "control plane listening") {
				t.Fatalf("exit=%d stdout=%q stderr=%q reads=%d", code, stdout, stderr, calls.Load())
			}
		})
	}
}

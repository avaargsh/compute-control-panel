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

// Synthetic TLS server and executable fixtures exercise the actual binary,
// not real Kubernetes credentials or MetaX hardware.
func TestNodeMetaXCapabilityCLI(t *testing.T) {
	for _, name := range []string{"stable", "missing_binding", "replacement", "revision_drift"} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				call := calls.Add(1)
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/v1/nodes/node" || r.Header.Get("Authorization") != "Bearer fixture-token" {
					t.Error("unexpected method, target or credential")
					w.WriteHeader(http.StatusForbidden)
					return
				}
				rv := "rv-1"
				if name == "revision_drift" && call == 2 {
					rv = "rv-2"
				}
				fmt.Fprintf(w, `{"apiVersion":"v1","kind":"Node","metadata":{"name":"node","uid":"node-uid","resourceVersion":%q}}`, rv)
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
			raw, expected := metaxCLIList, expectedMetaXFixture
			if name == "missing_binding" {
				expected = ""
			}
			if name == "replacement" {
				raw = strings.Replace(raw, "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb", "GPU-cccccccc-0000-1111-2222-bbbbbbbbbbbb", 1)
			}
			smi := write("mx-smi", "#!/bin/sh\ntest \"$#\" = 1 && test \"$1\" = '-L' || exit 2\nprintf '%s' '"+raw+"'\n", 0700)
			stdout, stderr, code := runCLI(t, []string{"--observe-node-metax"},
				"CCP_GPU_API_SERVER="+srv.URL,
				"CCP_GPU_API_CA_FILE="+write("ca.pem", string(ca), 0600),
				"CCP_GPU_API_TOKEN_FILE="+write("token", "fixture-token", 0600),
				"CCP_GPU_NODE_NAME=node", "CCP_GPU_NODE_UID=node-uid",
				"CCP_METAX_SMI="+smi, "CCP_METAX_EXPECTED_BINDINGS="+expected)
			if name == "stable" {
				var report struct {
					Schema      string                                        `json:"schema"`
					Observation gpuobservation.NodeMetaXCapabilityObservation `json:"node_capabilities"`
					Pinned      bool                                          `json:"api_node_pinned"`
					Matched     bool                                          `json:"expected_device_set_matched"`
					Verified    *bool                                         `json:"hardware_verified"`
				}
				if code != 0 || stderr != "" || calls.Load() != 2 || json.Unmarshal([]byte(stdout), &report) != nil || report.Schema != "ccp.node-metax-capabilities.v0" || !report.Pinned || !report.Matched || report.Verified == nil || *report.Verified || report.Observation.NodeUID != "node-uid" || len(report.Observation.Capabilities.Devices) != 2 {
					t.Fatalf("exit=%d stdout=%q stderr=%q reads=%d", code, stdout, stderr, calls.Load())
				}
				return
			}
			wantReads, reason := int32(2), "GPU_IDENTITY_CONFLICT"
			if name == "missing_binding" {
				wantReads, reason = 0, "GPU_METAX_CONFIG"
			}
			if name == "replacement" {
				wantReads = 1
			}
			if code != 1 || stdout != "" || calls.Load() != wantReads || !strings.Contains(stderr, "reason_code="+reason) || strings.Contains(stderr, "fixture-token") || strings.Contains(stderr, dir) || strings.Contains(stderr, "control plane listening") {
				t.Fatalf("exit=%d stdout=%q stderr=%q reads=%d", code, stdout, stderr, calls.Load())
			}
		})
	}
}

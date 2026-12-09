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

// Exercise the actual CLI, pinned TLS reader and local subprocess collectors.
// The server and device output are synthetic, not hardware evidence.
func TestNodeNVIDIACapabilityCLI(t *testing.T) {
	const uuid = "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"
	for _, name := range []string{"stable", "revision_drift", "metadata_mismatch"} {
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
			probe := write("nvml", "#!/bin/sh\nprintf '%s\\n' '"+uuid+",8589934592,1048576,42,0,67,23'\n", 0700)
			metadataUUID := uuid
			if name == "metadata_mismatch" {
				metadataUUID = "GPU-cccccccc-0000-1111-2222-bbbbbbbbbbbb"
			}
			smi := write("smi", "#!/bin/sh\ncase \"$1\" in\n--query-gpu=uuid,memory.total,memory.used) printf '%s\\n' '"+uuid+",8192,1';;\n--query-gpu=uuid,pci.bus_id,name,driver_version) printf '%s\\n' '"+metadataUUID+",00000000:AF:00.0,NVIDIA fixture,550.54.15';;\n*) exit 2;;\nesac\n", 0700)
			stdout, stderr, code := runCLI(t, []string{"--observe-node-nvidia", "--capabilities"},
				"CCP_GPU_API_SERVER="+srv.URL,
				"CCP_GPU_API_CA_FILE="+write("ca.pem", string(ca), 0600),
				"CCP_GPU_API_TOKEN_FILE="+write("token", "fixture-token", 0600),
				"CCP_GPU_NODE_NAME=node", "CCP_GPU_NODE_UID=node-uid",
				"CCP_NVML_PROBE="+probe, "CCP_NVIDIA_SMI="+smi, "CCP_EXPECTED_GPU_UUIDS="+uuid)
			if name == "stable" {
				var report struct {
					Schema            string                                         `json:"schema"`
					Observation       gpuobservation.NodeNVIDIACapabilityObservation `json:"node_capabilities"`
					APINodePinned     bool                                           `json:"api_node_pinned"`
					LocalHostAttested bool                                           `json:"local_host_attested"`
					Signed            bool                                           `json:"signed"`
					CapacityAuthority bool                                           `json:"capacity_authority"`
				}
				if code != 0 || stderr != "" || calls.Load() != 2 || json.Unmarshal([]byte(stdout), &report) != nil {
					t.Fatalf("exit=%d stdout=%q stderr=%q calls=%d", code, stdout, stderr, calls.Load())
				}
				o := report.Observation
				if report.Schema != "ccp.node-nvidia-capabilities.v0" || !report.APINodePinned || report.LocalHostAttested || report.Signed || report.CapacityAuthority || o.NodeUID != "node-uid" || o.NodeResourceVersion != "rv-1" || len(o.NVML.Devices) != 1 || len(o.Metadata.Devices) != 1 || o.NVML.Devices[0].TotalMemoryBytes == nil || *o.NVML.Devices[0].TotalMemoryBytes != 8589934592 || o.Metadata.Devices[0].PCIBDF != "0000:af:00.0" {
					t.Fatalf("invalid capability report: %+v", report)
				}
				return
			}
			wantReads, reason := int32(2), "GPU_IDENTITY_CONFLICT"
			if name == "metadata_mismatch" {
				wantReads, reason = 1, "GPU_SMI_FAILED"
			}
			if code != 1 || stdout != "" || calls.Load() != wantReads || !strings.Contains(stderr, "Node NVIDIA capability observation failed") || !strings.Contains(stderr, "reason_code="+reason) || strings.Contains(stderr, "fixture-token") || strings.Contains(stderr, "control plane listening") {
				t.Fatalf("exit=%d stdout=%q stderr=%q calls=%d", code, stdout, stderr, calls.Load())
			}
		})
	}
}

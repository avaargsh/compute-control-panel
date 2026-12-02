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

func TestNodeNVIDIAObservationCLI(t *testing.T) {
	const uuid = "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"
	for _, tc := range []string{"stable", "wrong UID", "replaced", "revision drift", "deleted", "denied", "wrong CA", "GPU mismatch", "missing UUIDs", "duplicate UUIDs", "invalid UUID", "relative probe", "same collectors"} {
		t.Run(tc, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				call := calls.Add(1)
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/v1/nodes/node" || r.Header.Get("Authorization") != "Bearer fixture-token" {
					t.Error("unexpected method, target or credential")
					w.WriteHeader(http.StatusForbidden)
					return
				}
				if tc == "denied" && call == 2 {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				uid, rv, deletion := "node-uid", "node/1", ""
				if tc == "wrong UID" || (tc == "replaced" && call == 2) {
					uid = "other-uid"
				}
				if tc == "revision drift" && call == 2 {
					rv = "node/2"
				}
				if tc == "deleted" && call == 2 {
					deletion = `,"deletionTimestamp":"2026-12-01T00:00:00Z"`
				}
				fmt.Fprintf(w, `{"apiVersion":"v1","kind":"Node","metadata":{"name":"node","uid":%q,"resourceVersion":%q%s}}`, uid, rv, deletion)
			}))
			defer srv.Close()
			dir := t.TempDir()
			write := func(name, contents string, mode os.FileMode) string {
				path := filepath.Join(dir, name)
				if err := os.WriteFile(path, []byte(contents), mode); err != nil {
					t.Fatal(err)
				}
				return path
			}
			ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
			if tc == "wrong CA" {
				ca = []byte("invalid CA")
			}
			marker := filepath.Join(dir, "collected")
			probe := write("nvml", "#!/bin/sh\nset -eu\ntest \"$#\" -eq 0\n: > \"$CCP_TEST_NODE_GPU_MARKER\"\nprintf '"+uuid+",8589934592,1048576,42,0,67,23\\n'\n", 0700)
			total := "8192"
			if tc == "GPU mismatch" {
				total = "8190"
			}
			smi := write("smi", "#!/bin/sh\nset -eu\ntest \"$#\" -eq 2\nprintf '"+uuid+", "+total+", 17\\n'\n", 0700)
			expected := uuid
			invalidConfig := true
			switch tc {
			case "missing UUIDs":
				expected = ""
			case "duplicate UUIDs":
				expected = uuid + " " + uuid
			case "invalid UUID":
				expected = "not-a-uuid"
			case "relative probe":
				probe = "nvml"
			case "same collectors":
				smi = probe
			default:
				invalidConfig = false
			}
			stdout, stderr, code := runCLI(t, []string{"--observe-node-nvidia"},
				"CCP_GPU_API_SERVER="+srv.URL,
				"CCP_GPU_API_CA_FILE="+write("ca.pem", string(ca), 0600),
				"CCP_GPU_API_TOKEN_FILE="+write("token", "fixture-token", 0600),
				"CCP_GPU_NODE_NAME=node", "CCP_GPU_NODE_UID=node-uid",
				"CCP_NVML_PROBE="+probe, "CCP_NVIDIA_SMI="+smi, "CCP_EXPECTED_GPU_UUIDS="+expected,
				"CCP_TEST_NODE_GPU_MARKER="+marker)
			if tc == "stable" {
				var report struct {
					Schema            string                              `json:"schema"`
					Observation       gpuobservation.NodeNVIDIAComparison `json:"node_observation"`
					APINodePinned     bool                                `json:"api_node_pinned"`
					LocalHostAttested bool                                `json:"local_host_attested"`
					Signed            bool                                `json:"signed"`
					CapacityAuthority bool                                `json:"capacity_authority"`
				}
				if code != 0 || stderr != "" || calls.Load() != 2 || json.Unmarshal([]byte(stdout), &report) != nil {
					t.Fatalf("exit=%d stdout=%q stderr=%q node reads=%d", code, stdout, stderr, calls.Load())
				}
				o := report.Observation
				if report.Schema != "ccp.node-nvidia-observation.v1" || !report.APINodePinned || report.LocalHostAttested || report.Signed || report.CapacityAuthority ||
					o.NodeName != "node" || o.NodeUID != "node-uid" || o.NodeResourceVersion != "node/1" ||
					len(o.Comparison.NVML.Devices) != 1 || o.Comparison.NVML.Devices[0].UUID != uuid ||
					o.StartedAt.After(o.Comparison.NVML.StartedAt) || o.FinishedAt.Before(o.Comparison.SMI.FinishedAt) {
					t.Fatalf("invalid unsigned Node observation: %+v", report)
				}
				return
			}
			if code != 1 || stdout != "" || !strings.Contains(stderr, "Node NVIDIA observation failed") || strings.Contains(stderr, "control plane listening") || strings.Contains(stderr, "fixture-token") {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
			wantCode := map[string]string{
				"wrong UID": "GPU_IDENTITY_BEFORE", "replaced": "GPU_IDENTITY_AFTER",
				"deleted": "GPU_IDENTITY_AFTER", "denied": "GPU_IDENTITY_AFTER",
				"revision drift": "GPU_IDENTITY_CONFLICT", "wrong CA": "GPU_API_CONFIG",
				"GPU mismatch": "GPU_INVENTORY_MISMATCH",
			}[tc]
			if invalidConfig {
				wantCode = "GPU_LOCAL_CONFIG"
			}
			if wantCode == "" || !strings.Contains(stderr, "reason_code="+wantCode) || !strings.Contains(stderr, "hint=") {
				t.Fatalf("case %s: expected diagnostic %s, got %q", tc, wantCode, stderr)
			}
			for _, private := range []string{uuid, dir, srv.URL, "node-uid", "node/1", "node/2", "8589934592", "8190"} {
				if strings.Contains(stderr, private) {
					t.Fatalf("case %s leaked private evidence", tc)
				}
			}
			wantCalls := int32(2)
			if tc == "wrong UID" || tc == "GPU mismatch" {
				wantCalls = 1
			}
			if tc == "wrong CA" || invalidConfig {
				wantCalls = 0
			}
			if calls.Load() != wantCalls {
				t.Fatalf("Node reads=%d want=%d", calls.Load(), wantCalls)
			}
			if tc == "wrong UID" || tc == "wrong CA" || invalidConfig {
				if _, err := os.Stat(marker); !os.IsNotExist(err) {
					t.Fatal("collector ran before successful Node and credential check")
				}
			}
		})
	}
}

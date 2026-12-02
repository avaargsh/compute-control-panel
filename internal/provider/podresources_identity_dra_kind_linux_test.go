package provider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
	"github.com/avaargsh/compute-control-panel/internal/kubeinventory"
)

// Positive simulated DRA reference correlation, not a physical allocation,
// claim UID attestation, or a proof of historical kubelet identity.
func TestKindScopedPodResourcesDRAIdentity(t *testing.T) {
	if os.Getenv("CCP_TEST_DISPOSABLE_IDENTITY") != "1" {
		t.Skip("requires disposable Kind API and simulated DRA driver")
	}
	for _, key := range []string{"CCP_IDENTITY_API", "CCP_IDENTITY_CA", "CCP_IDENTITY_TOKEN", "CCP_IDENTITY_NODE", "CCP_IDENTITY_NODE_UID", "CCP_IDENTITY_NAMESPACE", "CCP_IDENTITY_POD", "CCP_IDENTITY_POD_UID", "CCP_IDENTITY_CONTAINER", "CCP_IDENTITY_CLAIM"} {
		if os.Getenv(key) == "" {
			t.Fatalf("missing fixture variable %s", key)
		}
	}
	node, uid := os.Getenv("CCP_IDENTITY_NODE"), os.Getenv("CCP_IDENTITY_NODE_UID")
	namespace, pod, podUID := os.Getenv("CCP_IDENTITY_NAMESPACE"), os.Getenv("CCP_IDENTITY_POD"), os.Getenv("CCP_IDENTITY_POD_UID")
	if namespace != "ccp-kueue-smoke" {
		t.Fatal("unexpected simulated DRA namespace")
	}
	r, err := NewServiceAccountKubernetesObservationReader(os.Getenv("CCP_IDENTITY_API"), os.Getenv("CCP_IDENTITY_CA"), os.Getenv("CCP_IDENTITY_TOKEN"))
	if err != nil {
		t.Fatal(err)
	}
	live := gpuobservation.NewPodResourcesGRPCReader("/var/lib/kubelet/pod-resources/kubelet.sock", 0)
	got, err := r.CollectScopedPodResources(context.Background(), live, node, uid, namespace, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	want := gpuobservation.ClaimAssignment{Namespace: namespace, Pod: pod, Container: os.Getenv("CCP_IDENTITY_CONTAINER"), ClaimNamespace: namespace, ClaimName: os.Getenv("CCP_IDENTITY_CLAIM")}
	if got.NodeUID != uid || got.Namespace != namespace || !slices.Contains(got.Snapshot.ClaimReferences, want) {
		t.Fatal("scoped result missing expected real kubelet claim reference")
	}
	matches := 0
	for _, p := range got.Pods {
		if p.Namespace != namespace {
			t.Fatal("foreign Pod in scoped result")
		}
		if p.Name == pod {
			if p.UID != podUID || p.NodeName != node || p.ResourceVersion == "" || p.Deleting {
				t.Fatal("correlated Pod identity does not match the independently pinned Pod")
			}
			matches++
		}
	}
	if matches != 1 {
		t.Fatalf("expected exactly one correlated Pod identity, got %d", matches)
	}
	for _, a := range got.Snapshot.ClaimReferences {
		if a.Namespace != namespace || a.ClaimNamespace != namespace {
			t.Fatal("foreign Claim in scoped result")
		}
	}
	for _, a := range got.Snapshot.PluginAssignments {
		if a.Namespace != namespace {
			t.Fatal("foreign device assignment in scoped result")
		}
	}
	t.Run("ScopedNodeReferenceReader", func(t *testing.T) {
		const resource = "ccp-smoke.example/gpu"
		cfg := kubeinventory.Config{
			APIServer: os.Getenv("CCP_IDENTITY_API"), CAFile: os.Getenv("CCP_IDENTITY_CA"),
			TokenFile: os.Getenv("CCP_IDENTITY_TOKEN"), ClusterID: "disposable-kind",
			TenantID: "kind-tenant", ProjectID: "kind-project", ResourceNames: []string{resource},
			Timeout: 10 * time.Second, ObservationTTL: 30 * time.Second,
		}
		binding := kubeinventory.NodeReferenceBinding{NodeName: node, NodeUID: uid, Namespace: namespace}
		source := &countedKindPodResources{live: live}
		reader, err := kubeinventory.NewNodeReferenceReader(cfg, binding, source)
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		result, err := reader.Read(ctx, "kind-tenant", []string{"different-project"}, resource)
		if !errors.Is(err, kubeinventory.ErrScope) || result.State != gpuobservation.ReferencesUnknown ||
			result.Counts != nil || source.calls != 0 {
			t.Fatalf("unbound project did not fail closed: state=%s source_calls=%d err=%v", result.State, source.calls, err)
		}
		binding.NodeUID = "unbound-" + uid
		unbound, err := kubeinventory.NewNodeReferenceReader(cfg, binding, source)
		if err != nil {
			t.Fatal(err)
		}
		result, err = unbound.Read(ctx, "kind-tenant", []string{"kind-project"}, resource)
		if err == nil || result.State != gpuobservation.ReferencesUnknown || result.Counts != nil || source.calls != 0 {
			t.Fatalf("unbound Node did not fail closed: state=%s source_calls=%d err=%v", result.State, source.calls, err)
		}
		result, err = reader.Read(ctx, "kind-tenant", []string{"kind-project"}, resource)
		if err != nil || result.State != gpuobservation.ReferencesMatched || result.Counts == nil ||
			result.Counts.SameResourcePluginReferences != 0 || result.Counts.NamespaceClaimReferences < 1 || source.calls != 1 {
			t.Fatalf("no scoped match via real kubelet: state=%s counts=%+v source_calls=%d err=%v", result.State, result.Counts, source.calls, err)
		}
		t.Logf("scoped_reference_reader=PASS podresources=real-kubelet dra=simulated claims=%d no_capacity_authority=true", result.Counts.NamespaceClaimReferences)
	})
	t.Run("InstalledScopedNodeGPU", func(t *testing.T) {
		const uuid = "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"
		binary := os.Getenv("CCP_IDENTITY_CONTROL_PLANE")
		if binary == "" {
			t.Fatal("installed control-plane binary not supplied")
		}
		dir := t.TempDir()
		probe, smi := filepath.Join(dir, "nvml"), filepath.Join(dir, "smi")
		if err := os.WriteFile(probe, []byte("#!/bin/sh\nprintf '"+uuid+",8589934592,1048576,42,0,67,23\\n'\n"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(smi, []byte("#!/bin/sh\nprintf '"+uuid+", 8192, 17\\n'\n"), 0700); err != nil {
			t.Fatal(err)
		}
		run := func(scope, socket string, htmlReport bool) ([]byte, string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
			defer cancel()
			var cmd *exec.Cmd
			if htmlReport {
				cmd = exec.CommandContext(ctx, binary, "--observe-node-gpu", "--html")
			} else {
				cmd = exec.CommandContext(ctx, binary, "--observe-node-gpu")
			}
			cmd.Env = append(os.Environ(),
				"LISTEN_ADDR=invalid", "DATABASE_URL=not-used",
				"CCP_GPU_API_SERVER="+os.Getenv("CCP_IDENTITY_API"),
				"CCP_GPU_API_CA_FILE="+os.Getenv("CCP_IDENTITY_CA"),
				"CCP_GPU_API_TOKEN_FILE="+os.Getenv("CCP_IDENTITY_TOKEN"),
				"CCP_GPU_NODE_NAME="+node, "CCP_GPU_NODE_UID="+uid,
				"CCP_GPU_NAMESPACE="+scope, "CCP_GPU_PODRESOURCES_SOCKET="+socket,
				"CCP_NVML_PROBE="+probe, "CCP_NVIDIA_SMI="+smi, "CCP_EXPECTED_GPU_UUIDS="+uuid)
			var stderr strings.Builder
			cmd.Stderr = &stderr
			stdout, err := cmd.Output()
			return stdout, stderr.String(), err
		}
		const socket = "/var/lib/kubelet/pod-resources/kubelet.sock"
		raw, stderr, err := run(namespace, socket, false)
		var report struct {
			Schema            string                                  `json:"schema"`
			Observation       gpuobservation.ScopedNodeGPUObservation `json:"observation"`
			APINodePinned     bool                                    `json:"api_node_pinned"`
			NamespaceScoped   bool                                    `json:"namespace_scoped"`
			LocalHostAttested bool                                    `json:"local_host_attested"`
			Signed            bool                                    `json:"signed"`
			CapacityAuthority bool                                    `json:"capacity_authority"`
		}
		if err != nil || stderr != "" || json.Unmarshal(raw, &report) != nil {
			t.Fatalf("installed scoped Node GPU observation failed: %v", err)
		}
		o := report.Observation
		refs := o.References
		if report.Schema != "ccp.scoped-node-gpu-observation.v1" || !report.APINodePinned || !report.NamespaceScoped ||
			report.LocalHostAttested || report.Signed || report.CapacityAuthority ||
			o.NodeName != node || refs.NodeUID != uid || refs.NodeResourceVersion == "" || refs.Namespace != namespace ||
			len(o.Native.NVML.Devices) != 1 || o.Native.NVML.Devices[0].UUID != uuid ||
			refs.Snapshot.StartedAt.Before(o.Native.SMI.FinishedAt) || !slices.Contains(refs.Snapshot.ClaimReferences, want) {
			t.Fatal("installed observation did not preserve the native fixture and real kubelet claim")
		}
		matches := 0
		for _, p := range refs.Pods {
			if p.Namespace != namespace {
				t.Fatal("foreign Pod leaked")
			}
			if p.Name == pod && p.UID == podUID && p.NodeName == node && p.ResourceVersion != "" && !p.Deleting {
				matches++
			}
		}
		if matches != 1 {
			t.Fatal("installed observation missing independently pinned Pod UID")
		}
		for _, a := range refs.Snapshot.ClaimReferences {
			if a.Namespace != namespace || a.ClaimNamespace != namespace {
				t.Fatal("foreign claim leaked")
			}
		}
		for _, a := range refs.Snapshot.PluginAssignments {
			if a.Namespace != namespace {
				t.Fatal("foreign assignment leaked")
			}
		}
		html, stderr, err := run(namespace, socket, true)
		if err != nil || stderr != "" {
			t.Fatalf("installed scoped HTML observation failed: %v", err)
		}
		for _, expected := range []string{node, uid, namespace, uuid, podUID, pod + " / " + want.Container, namespace + " / " + want.ClaimName, `class="reference claim-reference"`, `id="workload-index-action"`, `class="workload-index-row"`, `class="workload-pod"`, "不映射到上方物理 UUID", "未签名 · 非容量权威", "default-src 'none'"} {
			if !strings.Contains(string(html), expected) {
				t.Fatal("installed scoped HTML omitted an expected fixture field or evidence warning")
			}
		}
		token, err := os.ReadFile(os.Getenv("CCP_IDENTITY_TOKEN"))
		if err != nil || strings.TrimSpace(string(token)) == "" {
			t.Fatal("fixture credential unreadable")
		}
		for _, private := range []string{dir, os.Getenv("CCP_IDENTITY_API"), strings.TrimSpace(string(token)), "<script", "<iframe"} {
			if strings.Contains(string(html), private) {
				t.Fatal("installed scoped HTML exposed credentials, configuration or executable markup")
			}
		}
		for _, tc := range []struct{ scope, socket, reason string }{
			{"default", socket, "GPU_IDENTITY_BEFORE"},
			{namespace, probe, "GPU_SOCKET_CONFIG"},
		} {
			for _, htmlReport := range []bool{false, true} {
				raw, stderr, err := run(tc.scope, tc.socket, htmlReport)
				exit, ok := err.(*exec.ExitError)
				if !ok || exit.ExitCode() != 1 || len(raw) != 0 || strings.Contains(stderr, "control plane listening") ||
					!strings.Contains(stderr, "reason_code="+tc.reason) || !strings.Contains(stderr, "hint=") {
					t.Fatal("denied namespace or invalid socket did not fail closed with public diagnostic")
				}
				for _, private := range []string{dir, uid, uuid, podUID, os.Getenv("CCP_IDENTITY_API")} {
					if strings.Contains(stderr, private) {
						t.Fatal("private identity leaked from denied scoped observation")
					}
				}
			}
		}
		t.Log("installed_scoped_node_gpu=PASS node_api=real-kind podresources=real-kubelet dra=simulated native_fixture=cpu host_attested=false capacity_authority=false")
		t.Log("installed_scoped_node_gpu_html=PASS node_api=real-kind podresources=real-kubelet dra=simulated native_fixture=cpu scope_denial=verified socket_denial=verified physical_gpu=false")
	})
	t.Log("real API + kubelet correlated a simulated DRA Claim reference to the pinned Pod UID (not physical GPU evidence)")
}

// The counter witnesses whether denied reads reached the real local socket.
type countedKindPodResources struct {
	live  *gpuobservation.PodResourcesGRPCReader
	calls int
}

func (s *countedKindPodResources) List(ctx context.Context) (*gpuobservation.PodResourcesResponse, error) {
	s.calls++
	return s.live.List(ctx)
}

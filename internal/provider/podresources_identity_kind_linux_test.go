package provider

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

// This opt-in test observes the disposable node only, using a dedicated
// ServiceAccount and real kubelet. Empty allocation data is not FREE evidence.
func TestKindScopedPodResourcesIdentity(t *testing.T) {
	if os.Getenv("CCP_TEST_DISPOSABLE_IDENTITY") != "1" {
		t.Skip("requires disposable Kind API and kubelet")
	}
	for _, key := range []string{"CCP_IDENTITY_API", "CCP_IDENTITY_CA", "CCP_IDENTITY_TOKEN", "CCP_IDENTITY_NODE", "CCP_IDENTITY_NODE_UID", "CCP_IDENTITY_POD"} {
		if os.Getenv(key) == "" {
			t.Fatalf("missing fixture variable %s", key)
		}
	}
	const namespace = "kube-system"
	node, uid, pod := os.Getenv("CCP_IDENTITY_NODE"), os.Getenv("CCP_IDENTITY_NODE_UID"), os.Getenv("CCP_IDENTITY_POD")
	r, err := NewServiceAccountKubernetesObservationReader(os.Getenv("CCP_IDENTITY_API"), os.Getenv("CCP_IDENTITY_CA"), os.Getenv("CCP_IDENTITY_TOKEN"))
	if err != nil {
		t.Fatal(err)
	}
	live := gpuobservation.NewPodResourcesGRPCReader("/var/lib/kubelet/pod-resources/kubelet.sock", 0)
	calls := 0
	reader := scopedIdentityListFunc(func(ctx context.Context) (*gpuobservation.PodResourcesResponse, error) {
		calls++
		response, err := live.List(ctx)
		if err != nil {
			return nil, err
		}
		found := false
		for _, p := range response.Pods {
			if p.Namespace == namespace && p.Name == pod {
				for _, c := range p.Containers {
					found = found || c.Name == "kube-proxy"
				}
			}
		}
		if !found {
			t.Fatal("real kubelet did not return the known kube-proxy container")
		}
		return response, nil
	})
	ctx := context.Background()
	// Independently verify the known Pod is in the real API's scoped list.
	var page kubeObjectList
	if err := r.read(ctx, "/api/v1/namespaces/kube-system/pods?fieldSelector=spec.nodeName%3D"+node, &page); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range page.Items {
		if p.Metadata.Name == pod && p.Metadata.Namespace == namespace && p.Metadata.UID != "" && p.Spec.NodeName == node {
			found = true
		}
	}
	if !found {
		t.Fatal("real API did not return the known Pod identity")
	}
	got, err := r.CollectScopedPodResources(ctx, reader, node, uid, namespace, 10*time.Second)
	if err != nil || calls != 1 || got.NodeUID != uid || got.Namespace != namespace || got.Snapshot.StartedAt.IsZero() || len(got.Pods) != 0 || len(got.Snapshot.PluginAssignments) != 0 || len(got.Snapshot.ClaimReferences) != 0 {
		t.Fatalf("CPU-only scoped collection did not satisfy its contract: calls=%d err=%v", calls, err)
	}
	for _, q := range []struct{ uid, namespace string }{{uid + "-wrong", namespace}, {uid, "default"}} {
		before := calls
		got, err := r.CollectScopedPodResources(ctx, reader, node, q.uid, q.namespace, 10*time.Second)
		if err == nil || calls != before || got.NodeUID != "" || len(got.Pods) != 0 {
			t.Fatal("invalid Node identity or denied namespace did not fail before kubelet List")
		}
	}
	t.Log("real API + kubelet scoped identity collection and early rejection passed (CPU-only, no GPU assignments)")
	t.Run("PinnedNodeNVIDIA", func(t *testing.T) {
		const uuid = "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"
		dir := t.TempDir()
		probe, smi := filepath.Join(dir, "nvml"), filepath.Join(dir, "smi")
		if err := os.WriteFile(probe, []byte("#!/bin/sh\nprintf '"+uuid+",8589934592,1048576,42,0,67,23\\n'\n"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(smi, []byte("#!/bin/sh\nprintf '"+uuid+", 8192, 17\\n'\n"), 0700); err != nil {
			t.Fatal(err)
		}
		// Real scoped API reads, but only synthetic native observations.
		expected := []string{uuid}
		got, err := r.CollectNodeNVIDIAComparison(ctx, node, uid, probe, smi, expected)
		if err != nil || got.NodeUID != uid || got.NodeName != node || got.NodeResourceVersion == "" || len(got.Comparison.NVML.Devices) != 1 || got.Comparison.NVML.Devices[0].UUID != uuid {
			t.Fatalf("pinned Node observation failed: %v", err)
		}
		for _, target := range []struct{ node, uid string }{{node, uid + "-wrong"}, {"not-granted", uid}} {
			denied, err := r.CollectNodeNVIDIAComparison(ctx, target.node, target.uid, probe, smi, expected)
			if err == nil || denied.NodeUID != "" || len(denied.Comparison.NVML.Devices) != 0 {
				t.Fatal("wrong Node or denied API target produced an observation")
			}
		}
		t.Log("node_nvidia_observation=PASS node_api=real-kind native_fixture=cpu host_attested=false capacity_authority=false")

		binary := os.Getenv("CCP_IDENTITY_CONTROL_PLANE")
		if binary == "" {
			t.Fatal("installed control-plane binary not supplied")
		}
		run := func(nodeUID string) ([]byte, string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary, "--observe-node-nvidia")
			cmd.Env = append(os.Environ(),
				"LISTEN_ADDR=invalid", "DATABASE_URL=not-used",
				"CCP_GPU_API_SERVER="+os.Getenv("CCP_IDENTITY_API"),
				"CCP_GPU_API_CA_FILE="+os.Getenv("CCP_IDENTITY_CA"),
				"CCP_GPU_API_TOKEN_FILE="+os.Getenv("CCP_IDENTITY_TOKEN"),
				"CCP_GPU_NODE_NAME="+node, "CCP_GPU_NODE_UID="+nodeUID,
				"CCP_NVML_PROBE="+probe, "CCP_NVIDIA_SMI="+smi, "CCP_EXPECTED_GPU_UUIDS="+uuid)
			var stderr strings.Builder
			cmd.Stderr = &stderr
			stdout, err := cmd.Output()
			return stdout, stderr.String(), err
		}
		raw, stderr, err := run(uid)
		var report struct {
			Schema            string                              `json:"schema"`
			Observation       gpuobservation.NodeNVIDIAComparison `json:"node_observation"`
			APINodePinned     bool                                `json:"api_node_pinned"`
			LocalHostAttested bool                                `json:"local_host_attested"`
			Signed            bool                                `json:"signed"`
			CapacityAuthority bool                                `json:"capacity_authority"`
		}
		if err != nil || stderr != "" || json.Unmarshal(raw, &report) != nil {
			t.Fatalf("installed Node observation failed: %v", err)
		}
		o := report.Observation
		if report.Schema != "ccp.node-nvidia-observation.v1" || !report.APINodePinned || report.LocalHostAttested || report.Signed || report.CapacityAuthority ||
			o.NodeName != node || o.NodeUID != uid || o.NodeResourceVersion == "" || len(o.Comparison.NVML.Devices) != 1 || o.Comparison.NVML.Devices[0].UUID != uuid {
			t.Fatal("invalid installed Node observation")
		}
		raw, stderr, err = run(uid + "-wrong")
		exit, ok := err.(*exec.ExitError)
		if !ok || exit.ExitCode() != 1 || len(raw) != 0 || !strings.Contains(stderr, "Node NVIDIA observation failed") || strings.Contains(stderr, "control plane listening") {
			t.Fatal("installed binary did not deny wrong Node UID")
		}
		t.Log("installed_node_nvidia_observation=PASS node_api=real-kind native_fixture=cpu host_attested=false capacity_authority=false")
	})
}

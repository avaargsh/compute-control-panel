package provider

import (
	"context"
	"os"
	"path/filepath"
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
		if err := os.WriteFile(probe, []byte("#!/bin/sh\nprintf '"+uuid+",8589934592,1048576,42,0\\n'\n"), 0700); err != nil {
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
	})
}

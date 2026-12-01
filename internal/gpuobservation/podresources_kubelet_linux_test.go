package gpuobservation

import (
	"context"
	"os"
	"testing"
)

const livePodResourcesSocket = "/var/lib/kubelet/pod-resources/kubelet.sock"

func TestLiveKubeletPodResourcesV1(t *testing.T) {
	if os.Getenv("CCP_TEST_DISPOSABLE_KUBELET_PODRESOURCES") != "1" {
		t.Skip("requires the disposable Kind node and its real kubelet")
	}
	const namespace = "kube-system"
	podName := os.Getenv("CCP_TEST_PODRESOURCES_EXPECT_POD")
	if !validObservationID(podName) {
		t.Fatal("missing or invalid expected kube-proxy Pod name")
	}
	reader := NewPodResourcesGRPCReader(livePodResourcesSocket, 0)
	response, err := reader.List(context.Background())
	if err != nil {
		t.Fatalf("read the real kubelet v1 socket: %v", err)
	}
	snapshot, err := NormalizePodResources(response)
	if err != nil {
		t.Fatalf("normalize the kubelet v1 response: %v", err)
	}

	for _, p := range response.Pods {
		if p.Namespace != namespace || p.Name != podName {
			continue
		}
		for _, c := range p.Containers {
			if c.Name != "kube-proxy" {
				continue
			}
			t.Logf("real kubelet v1 List: found %s/%s/%s; pods=%d device_assignments=%d claim_references=%d (not GPU evidence)",
				namespace, podName, c.Name, len(response.Pods), len(snapshot.PluginAssignments), len(snapshot.ClaimReferences))
			return
		}
		t.Fatalf("kubelet returned %s/%s without the expected kube-proxy container", namespace, podName)
	}
	t.Fatalf("real kubelet v1 List did not contain %s/%s among %d pods", namespace, podName, len(response.Pods))
}

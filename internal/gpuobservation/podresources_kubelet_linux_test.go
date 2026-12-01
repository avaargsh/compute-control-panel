package gpuobservation

import (
	"context"
	"os"
	"slices"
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

func TestLiveKubeletPodResourcesDRAClaim(t *testing.T) {
	if os.Getenv("CCP_TEST_DISPOSABLE_KUBELET_PODRESOURCES") != "1" {
		t.Skip("requires the disposable Kind node and its simulated DRA driver")
	}
	namespace := os.Getenv("CCP_TEST_PODRESOURCES_EXPECT_NAMESPACE")
	want := ClaimAssignment{
		Namespace:      namespace,
		Pod:            os.Getenv("CCP_TEST_PODRESOURCES_EXPECT_POD"),
		Container:      os.Getenv("CCP_TEST_PODRESOURCES_EXPECT_CONTAINER"),
		ClaimNamespace: namespace,
		ClaimName:      os.Getenv("CCP_TEST_PODRESOURCES_EXPECT_CLAIM"),
	}
	for _, id := range []string{want.Namespace, want.Pod, want.Container, want.ClaimName} {
		if !validObservationID(id) {
			t.Fatal("missing or invalid expected DRA claim inputs")
		}
	}
	reader := NewPodResourcesGRPCReader(livePodResourcesSocket, 0)
	snapshot, err := CollectPodResources(t.Context(), reader)
	if err != nil {
		t.Fatalf("observe DRA claims through real kubelet v1 socket: %v", err)
	}
	if !slices.Contains(snapshot.ClaimReferences, want) {
		t.Fatalf("kubelet did not report the expected synthetic DRA reference %+v (%d references observed)", want, len(snapshot.ClaimReferences))
	}
	t.Logf("real kubelet v1 List: matched simulated DRA claim %s/%s to %s/%s/%s (not physical GPU evidence)",
		want.ClaimNamespace, want.ClaimName, want.Namespace, want.Pod, want.Container)
}

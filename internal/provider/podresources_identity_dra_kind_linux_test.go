package provider

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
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
	t.Log("real API + kubelet correlated a simulated DRA Claim reference to the pinned Pod UID (not physical GPU evidence)")
}

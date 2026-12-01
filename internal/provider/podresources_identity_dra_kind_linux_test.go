package provider

import (
	"context"
	"errors"
	"os"
	"slices"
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

package provider

import (
	"errors"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
	"strings"
	"testing"
	"time"
)

func TestPreviewQuantityExactSubset(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"2", "2000m"}, {"0.125", "125m"}, {"0", ""}, {"0.0001", ""}, {"0.000", ""}, {"1e2", ""}, {"-1", ""}, {"1.001", "1001m"}, {"2147484", ""},
	} {
		got, ok := previewCPU(tc.in)
		if got != tc.want || ok != (tc.want != "") {
			t.Fatalf("CPU %q: %q %t", tc.in, got, ok)
		}
	}
	for _, tc := range []struct{ in, want string }{
		{"4Gi", "4Gi"}, {"512Mi", "512Mi"}, {"0Gi", ""}, {"1.5Gi", ""}, {"4G", ""}, {"4096", ""}, {"999999999999999Ti", ""}, {"1ki", ""},
	} {
		got, ok := previewMemory(tc.in)
		if got != tc.want || ok != (tc.want != "") {
			t.Fatalf("memory %q: %q %t", tc.in, got, ok)
		}
	}
}

func TestJobPreviewRejectsUnresolvedIntent(t *testing.T) {
	req := kueueAdapterRequest()
	req.DesiredGeneration = 1
	pin := KueueQueueRoutePin{ClusterNamespaceUID: "anchor", Namespace: "team-a", NamespaceUID: "ns", LocalQueueName: "local-a", LocalQueueUID: "lq", ClusterQueueName: "cluster-a", ClusterQueueUID: "cq", FlavorName: "flavor-a", FlavorUID: "rf"}
	ref := func(namespace, name, uid string) KubernetesResourceRef {
		return KubernetesResourceRef{Namespace: namespace, Name: name, UID: uid, ResourceVersion: "rv"}
	}
	now := time.Now()
	observation := KueueQueueRouteObservation{APIVersion: "kueue.x-k8s.io/v1beta2", ClusterAnchor: ref("", "kube-system", "anchor"), Namespace: ref("", "team-a", "ns"), LocalQueue: ref("team-a", "local-a", "lq"), ClusterQueue: ref("", "cluster-a", "cq"), ResourceFlavor: ref("", "flavor-a", "rf"), ReadStartedAt: now, ReadCompletedAt: now.Add(time.Second)}
	policy := JobPreviewPolicy{TenantID: req.TenantID, ProjectID: "project-a", PoolID: "pool-a", ProviderID: req.ProviderID, Image: "registry.example/preview@sha256:" + strings.Repeat("a", 64), Route: pin}
	makeIntent := func() workloadintent.WorkloadCreateRequest {
		return workloadintent.WorkloadCreateRequest{APIVersion: workloadintent.APIVersion, ProjectID: "project-a", OwnerRef: workloadintent.WorkloadOwnerRef{Service: "agent-runtime", ResourceType: "run", ResourceID: "run-a"}, Resources: &workloadintent.WorkloadResourcesRequest{CPU: "0.125", Memory: "512Mi"}}
	}
	if _, err := RenderExplicitJobPreviewCandidate(req, makeIntent(), "pool-a", policy, observation); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		modify func(*workloadintent.WorkloadCreateRequest)
	}{
		{"unresolved-profile", func(i *workloadintent.WorkloadCreateRequest) {
			i.Resources = nil
			i.ComputeProfileRef = &workloadintent.WorkloadComputeProfileRef{ID: "unknown", Revision: "1"}
		}},
		{"unknown-storage", func(i *workloadintent.WorkloadCreateRequest) { s := "1Gi"; i.Resources.Storage = &s }},
		{"unresolved-selector", func(i *workloadintent.WorkloadCreateRequest) {
			i.Constraints = &workloadintent.WorkloadConstraintsRequest{PoolSelector: map[string]string{"x": "y"}}
		}},
		{"unresolved-duration", func(i *workloadintent.WorkloadCreateRequest) {
			n := 10
			i.Constraints = &workloadintent.WorkloadConstraintsRequest{MaxDurationSeconds: &n}
		}},
		{"multiple-accelerators", func(i *workloadintent.WorkloadCreateRequest) {
			i.Resources.Accelerators = []workloadintent.WorkloadAcceleratorRequest{{Vendor: "nvidia", Model: "H100", Count: 1}, {Vendor: "nvidia", Model: "A100", Count: 1}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := makeIntent()
			tc.modify(&i)
			if v, err := RenderExplicitJobPreviewCandidate(req, i, "pool-a", policy, observation); len(v) != 0 || !errors.Is(err, ErrJobPreviewUnavailable) {
				t.Fatalf("unresolved intent rendered: %s %v", v, err)
			}
		})
	}
}

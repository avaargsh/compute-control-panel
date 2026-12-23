package provider

import (
	"encoding/json"
	"errors"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
	"reflect"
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
	policy := JobPreviewPolicy{TenantID: req.TenantID, ProjectID: "project-a", PoolID: "pool-a", ProviderID: req.ProviderID, Image: "registry.example/preview@sha256:" + strings.Repeat("a", 64), Route: pin, ClassID: "cpu-batch", ClassRevision: "v1", ServiceAccount: "batch-preview", MaxCPUMilli: 125, MaxMemoryBytes: 512 << 20, MaxDurationSeconds: 900}
	makeIntent := func() workloadintent.WorkloadCreateRequest {
		return workloadintent.WorkloadCreateRequest{APIVersion: workloadintent.APIVersion, ProjectID: "project-a", OwnerRef: workloadintent.WorkloadOwnerRef{Service: "agent-runtime", ResourceType: "run", ResourceID: "run-a"}, Resources: &workloadintent.WorkloadResourcesRequest{CPU: "0.125", Memory: "512Mi"}}
	}
	raw, err := RenderExplicitJobPreviewCandidate(req, makeIntent(), "pool-a", policy, observation)
	if err != nil {
		t.Fatal(err)
	}
	var job kueueBatchJob
	if err := json.Unmarshal(raw, &job); err != nil {
		t.Fatal(err)
	}
	pod := job.Spec.Template.Spec
	container := pod.Containers[0]
	if !job.Spec.Suspend || job.Spec.BackoffLimit == nil || *job.Spec.BackoffLimit != 0 || job.Spec.ActiveDeadlineSeconds == nil || *job.Spec.ActiveDeadlineSeconds != 900 ||
		job.Metadata.Annotations["compute-control-panel.io/batch-class"] != "cpu-batch" || job.Metadata.Annotations["compute-control-panel.io/batch-class-revision"] != "v1" ||
		pod.ServiceAccountName != "batch-preview" || pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken ||
		container.SecurityContext == nil || container.SecurityContext.RunAsNonRoot == nil || !*container.SecurityContext.RunAsNonRoot ||
		container.SecurityContext.AllowPrivilegeEscalation == nil || *container.SecurityContext.AllowPrivilegeEscalation ||
		container.SecurityContext.SeccompProfile == nil || container.SecurityContext.SeccompProfile.Type != "RuntimeDefault" ||
		container.SecurityContext.Capabilities == nil || !reflect.DeepEqual(container.SecurityContext.Capabilities.Drop, []string{"ALL"}) ||
		!reflect.DeepEqual(container.Resources.Requests, container.Resources.Limits) {
		t.Fatalf("unsafe bounded preview: %s", raw)
	}
	originalClassDigest := job.Metadata.Annotations["compute-control-panel.io/batch-class-digest"]
	if !workloadintent.ValidDigest(originalClassDigest) {
		t.Fatal("missing class digest")
	}
	changedClass := policy
	changedClass.MaxCPUMilli++
	raw, err = RenderExplicitJobPreviewCandidate(req, makeIntent(), "pool-a", changedClass, observation)
	if err != nil || json.Unmarshal(raw, &job) != nil || job.Metadata.Annotations["compute-control-panel.io/batch-class-digest"] == originalClassDigest {
		t.Fatal("changed policy reused class digest")
	}
	bounded := makeIntent()
	shorter := 60
	bounded.Constraints = &workloadintent.WorkloadConstraintsRequest{MaxDurationSeconds: &shorter}
	raw, err = RenderExplicitJobPreviewCandidate(req, bounded, "pool-a", policy, observation)
	if err != nil || json.Unmarshal(raw, &job) != nil || *job.Spec.ActiveDeadlineSeconds != 60 {
		t.Fatalf("shorter task deadline not honored: %v", err)
	}
	// Explicit placement is part of the immutable class. The currently
	// observed Flavor must exactly match it, not just have the same UID.
	class := policy
	class.FlavorNodeLabels = map[string]string{"preview.ccp.example/gpu-model": "A100"}
	changed := observation
	changed.FlavorPlacement = `{"preview.ccp.example/gpu-model":"A100"}`
	raw, err = RenderExplicitJobPreviewCandidate(req, makeIntent(), "pool-a", class, changed)
	if err != nil || json.Unmarshal(raw, &job) != nil || !reflect.DeepEqual(job.Spec.Template.Spec.NodeSelector, class.FlavorNodeLabels) ||
		job.Metadata.Annotations["compute-control-panel.io/batch-class-digest"] == originalClassDigest {
		t.Fatalf("trusted placement missing: %s %v", raw, err)
	}
	for _, observed := range []string{"", "unsupported", `{"preview.ccp.example/gpu-model":"foreign"}`, `{"extra":"x","preview.ccp.example/gpu-model":"A100"}`} {
		changed.FlavorPlacement = observed
		if raw, err := RenderExplicitJobPreviewCandidate(req, makeIntent(), "pool-a", class, changed); raw != nil || !errors.Is(err, ErrJobPreviewUnavailable) {
			t.Fatalf("flavor drift accepted: %q, %s %v", observed, raw, err)
		}
	}
	empty := policy
	empty.FlavorNodeLabels = map[string]string{}
	if d, _ := BoundedBatchCapabilityDigest(empty); d != originalClassDigest {
		t.Fatal("empty label set changed ordinary class identity")
	}
	for _, tc := range []struct {
		name string
		edit func(*JobPreviewPolicy)
	}{
		{"missing class", func(p *JobPreviewPolicy) { p.ClassID = "" }},
		{"missing revision", func(p *JobPreviewPolicy) { p.ClassRevision = "" }},
		{"missing service account", func(p *JobPreviewPolicy) { p.ServiceAccount = "" }},
		{"invalid deadline", func(p *JobPreviewPolicy) { p.MaxDurationSeconds = 86401 }},
		{"zero max cpu", func(p *JobPreviewPolicy) { p.MaxCPUMilli = 0 }},
		{"too little cpu", func(p *JobPreviewPolicy) { p.MaxCPUMilli = 124 }},
		{"too little memory", func(p *JobPreviewPolicy) { p.MaxMemoryBytes = (512 << 20) - 1 }},
		{"gpu in cpu class", func(p *JobPreviewPolicy) { p.MaxAccelerators = 1 }},
		{"gpu class no demand", func(p *JobPreviewPolicy) {
			p.MaxAccelerators = 2
			p.Accelerator = &JobPreviewAcceleratorMapping{Vendor: "nvidia", Model: "H100", ResourceName: "example.com/gpu"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := policy
			tc.edit(&v)
			if raw, err := RenderExplicitJobPreviewCandidate(req, makeIntent(), "pool-a", v, observation); len(raw) != 0 || !errors.Is(err, ErrJobPreviewUnavailable) {
				t.Fatalf("invalid class rendered: %s %v", raw, err)
			}
		})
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
		{"excess-duration", func(i *workloadintent.WorkloadCreateRequest) {
			n := 901
			i.Constraints = &workloadintent.WorkloadConstraintsRequest{MaxDurationSeconds: &n}
		}},
		{"gpu-demand-in-cpu-class", func(i *workloadintent.WorkloadCreateRequest) {
			i.Resources.Accelerators = []workloadintent.WorkloadAcceleratorRequest{{Vendor: "nvidia", Model: "H100", Count: 1}}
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

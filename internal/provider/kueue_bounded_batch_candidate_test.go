package provider

import (
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

func TestBoundedBatchRejectsUnsafeReadback(t *testing.T) {
	req := kueueAdapterRequest()
	req.DesiredGeneration = 1
	pin := KueueQueueRoutePin{ClusterNamespaceUID: "anchor", Namespace: "team-a", NamespaceUID: "ns", LocalQueueName: "local-a", LocalQueueUID: "lq", ClusterQueueName: "cluster-a", ClusterQueueUID: "cq", FlavorName: "flavor-a", FlavorUID: "rf"}
	ref := func(ns, name, uid string) KubernetesResourceRef {
		return KubernetesResourceRef{Namespace: ns, Name: name, UID: uid, ResourceVersion: "rv"}
	}
	now := time.Now()
	route := KueueQueueRouteObservation{APIVersion: "kueue.x-k8s.io/v1beta2", ClusterAnchor: ref("", "kube-system", "anchor"), Namespace: ref("", "team-a", "ns"), LocalQueue: ref("team-a", "local-a", "lq"), ClusterQueue: ref("", "cluster-a", "cq"), ResourceFlavor: ref("", "flavor-a", "rf"), ReadStartedAt: now, ReadCompletedAt: now}
	policy := JobPreviewPolicy{TenantID: req.TenantID, ProjectID: "project-a", PoolID: "pool-a", ProviderID: req.ProviderID, Image: "registry.example/batch@sha256:" + strings.Repeat("a", 64), Route: pin, ClassID: "gpu-batch", ClassRevision: "v1", ServiceAccount: "batch-preview", MaxCPUMilli: 2000, MaxMemoryBytes: 4 << 30, MaxAccelerators: 2, MaxDurationSeconds: 900, Accelerator: &JobPreviewAcceleratorMapping{Vendor: "nvidia", Model: "H100", ResourceName: "example.com/gpu"}}
	intent := workloadintent.WorkloadCreateRequest{APIVersion: workloadintent.APIVersion, ProjectID: "project-a", OwnerRef: workloadintent.WorkloadOwnerRef{Service: "agent-runtime", ResourceType: "run", ResourceID: "run-a"}, Resources: &workloadintent.WorkloadResourcesRequest{CPU: "2", Memory: "4Gi", Accelerators: []workloadintent.WorkloadAcceleratorRequest{{Vendor: "nvidia", Model: "H100", Count: 2}}}}
	digest, err := BoundedBatchCapabilityDigest(policy)
	if err != nil {
		t.Fatal(err)
	}
	b, err := PrepareBoundedBatchCandidate(req, intent, "pool-a", digest, policy, route)
	if err != nil {
		t.Fatal(err)
	}
	policy.MaxDurationSeconds++
	if _, err := PrepareBoundedBatchCandidate(req, intent, "pool-a", digest, policy, route); !errors.Is(err, ErrJobPreviewUnavailable) {
		t.Fatalf("drift: %v", err)
	}
	// Actual 1.36 Job response shape, stated explicitly and independently of
	// the verifier. The integration fixture checks the true server response.
	server := `{"apiVersion":"batch/v1","kind":"Job","metadata":{"uid":"uid1","resourceVersion":"42","namespace":"team-a","name":"NAME","annotations":ANNOTATIONS,"labels":{"kueue.x-k8s.io/queue-name":"local-a"}},"spec":{"activeDeadlineSeconds":900,"backoffLimit":0,"completionMode":"NonIndexed","completions":1,"manualSelector":false,"parallelism":1,"podReplacementPolicy":"TerminatingOrFailed","selector":{"matchLabels":{"batch.kubernetes.io/controller-uid":"uid1"}},"suspend":true,"template":{"metadata":{"labels":{"batch.kubernetes.io/controller-uid":"uid1","batch.kubernetes.io/job-name":"NAME","controller-uid":"uid1","job-name":"NAME"}},"spec":{"automountServiceAccountToken":false,"containers":[{"image":"IMAGE","imagePullPolicy":"IfNotPresent","name":"ccp-preview","resources":{"limits":{"cpu":"2","memory":"4Gi","example.com/gpu":"2"},"requests":{"cpu":"2","memory":"4Gi","example.com/gpu":"2"}},"securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]},"runAsNonRoot":true,"seccompProfile":{"type":"RuntimeDefault"}},"terminationMessagePath":"/dev/termination-log","terminationMessagePolicy":"File"}],"dnsPolicy":"ClusterFirst","restartPolicy":"Never","schedulerName":"default-scheduler","securityContext":{},"serviceAccount":"batch-preview","serviceAccountName":"batch-preview","terminationGracePeriodSeconds":30}}},"status":{}}`
	annotations, _ := json.Marshal(b.job.Metadata.Annotations)
	server = strings.NewReplacer("NAME", b.job.Metadata.Name, "IMAGE", b.job.Spec.Template.Spec.Containers[0].Image, "ANNOTATIONS", string(annotations)).Replace(server)
	if !b.exactBoundedBatchJob([]byte(server), true) {
		t.Fatal("expected exact normalized API response")
	}
	for _, tc := range []struct{ name, from, to string }{
		{"changed image", b.job.Spec.Template.Spec.Containers[0].Image, "attacker.example/bad"},
		{"env injection", `"imagePullPolicy":"IfNotPresent"`, `"env":[{"name":"TOKEN","value":"bad"}],"imagePullPolicy":"IfNotPresent"`},
		{"init container", `"dnsPolicy":"ClusterFirst"`, `"initContainers":[{"name":"hidden","image":"bad"}],"dnsPolicy":"ClusterFirst"`},
		{"host network", `"dnsPolicy":"ClusterFirst"`, `"hostNetwork":true,"dnsPolicy":"ClusterFirst"`},
		{"volumes", `"dnsPolicy":"ClusterFirst"`, `"volumes":[{"name":"host","hostPath":{"path":"/"}}],"dnsPolicy":"ClusterFirst"`},
		{"command", `"name":"ccp-preview"`, `"command":["/bin/sh"],"name":"ccp-preview"`},
		{"security", `"runAsNonRoot":true`, `"runAsNonRoot":false`},
		{"privileged", `"runAsNonRoot":true`, `"privileged":true,"runAsNonRoot":true`},
		{"host label", `"schedulerName":"default-scheduler"`, `"nodeSelector":{"gpu":"other"},"schedulerName":"default-scheduler"`},
		{"resource", `"example.com/gpu":"2"`, `"example.com/gpu":"3"`},
		{"token", `"automountServiceAccountToken":false`, `"automountServiceAccountToken":true`},
		{"account", `"serviceAccountName":"batch-preview"`, `"serviceAccountName":"default"`},
		{"retries", `"backoffLimit":0`, `"backoffLimit":1`},
		{"deadline", `"activeDeadlineSeconds":900`, `"activeDeadlineSeconds":901`},
		{"selector", `"matchLabels":{"batch.kubernetes.io/controller-uid":"uid1"}`, `"matchLabels":{"batch.kubernetes.io/controller-uid":"other"}`},
		{"class", digest, "sha256:" + strings.Repeat("b", 64)},
		{"owner", `"uid":"uid1"`, `"ownerReferences":[{"uid":"uid2"}],"uid":"uid1"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Replace(server, tc.from, tc.to, 1)
			if got == server || !json.Valid([]byte(got)) {
				t.Fatal("invalid test mutation")
			}
			if b.exactBoundedBatchJob([]byte(got), false) {
				t.Fatal("changed Job was accepted")
			}
		})
	}
	unsuspended := strings.Replace(server, `"suspend":true`, `"suspend":false`, 1)
	if b.exactBoundedBatchJob([]byte(unsuspended), true) || !b.exactBoundedBatchJob([]byte(unsuspended), false) {
		t.Fatal("initial suspension vs later Kueue transition")
	}
	// Kueue 0.21 adds exactly four fields on admission; keep full spec
	// comparison and reject any drift in queues, deterministic workload name,
	// podset, or unrelated metadata. Metadata is not proof of admission.
	obj, _ := jsonObject([]byte(unsuspended))
	m := mapValue(mapValue(mapValue(obj, "spec"), "template"), "metadata")
	h := sha1.Sum([]byte("Job\nbatch\n" + b.job.Metadata.Name + "\nuid1"))
	workload := "job-" + b.job.Metadata.Name + "-" + fmt.Sprintf("%x", h)[:5]
	m["annotations"] = map[string]any{"kueue.x-k8s.io/workload": workload}
	l := mapValue(m, "labels")
	l["kueue.x-k8s.io/cluster-queue-name"] = "cluster-a"
	l["kueue.x-k8s.io/local-queue-name"] = "local-a"
	l["kueue.x-k8s.io/podset"] = "main"
	admitted, _ := json.Marshal(obj)
	if !b.exactBoundedBatchJob(admitted, false) || b.exactBoundedBatchJob(admitted, true) {
		t.Fatal("exact Kueue admitted template rejected or initial allowed")
	}
	for _, tc := range []struct{ name, from, to string }{
		{"different workload", workload, "job-incorrect"},
		{"different clusterqueue", `"cluster-a"`, `"cluster-other"`},
		{"different localqueue", `"kueue.x-k8s.io/local-queue-name":"local-a"`, `"kueue.x-k8s.io/local-queue-name":"other"`},
		{"different podset", `"kueue.x-k8s.io/podset":"main"`, `"kueue.x-k8s.io/podset":"other"`},
		{"untrusted annotation", `"kueue.x-k8s.io/workload":`, `"other":"x","kueue.x-k8s.io/workload":`},
		{"untrusted label", `"kueue.x-k8s.io/podset":`, `"other":"x","kueue.x-k8s.io/podset":`},
		{"injected environment", `"imagePullPolicy":"IfNotPresent"`, `"env":[{"name":"X","value":"Y"}],"imagePullPolicy":"IfNotPresent"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Replace(string(admitted), tc.from, tc.to, 1)
			if got == string(admitted) || !json.Valid([]byte(got)) || b.exactBoundedBatchJob([]byte(got), false) {
				t.Fatal("drift accepted or invalid test mutation")
			}
		})
	}
	policy.MaxDurationSeconds-- // restore the original class after drift test
	policy.FlavorNodeLabels = map[string]string{"preview.ccp.example/gpu-model": "H100"}
	route.FlavorPlacement = `{"preview.ccp.example/gpu-model":"H100"}`
	gpuDigest, err := BoundedBatchCapabilityDigest(policy)
	if err != nil {
		t.Fatal(err)
	}
	gpu, err := PrepareBoundedBatchCandidate(req, intent, "pool-a", gpuDigest, policy, route)
	if err != nil {
		t.Fatal(err)
	}
	gpuJob, _ := jsonObject(admitted)
	mapValue(gpuJob, "metadata")["annotations"] = gpu.job.Metadata.Annotations
	// Re-decode annotations as a JSON object, matching the server data.
	gp := mapValue(mapValue(mapValue(gpuJob, "spec"), "template"), "spec")
	gp["nodeSelector"] = map[string]any{"preview.ccp.example/gpu-model": "H100"}
	gpuWire, _ := json.Marshal(gpuJob)
	if !gpu.exactBoundedBatchJob(gpuWire, false) {
		t.Fatal("exact pinned GPU placement rejected")
	}
	for _, selector := range []map[string]any{nil, {"preview.ccp.example/gpu-model": "A100"}, {"preview.ccp.example/gpu-model": "H100", "extra": "x"}} {
		if selector == nil {
			delete(gp, "nodeSelector")
		} else {
			gp["nodeSelector"] = selector
		}
		bad, _ := json.Marshal(gpuJob)
		if gpu.exactBoundedBatchJob(bad, false) {
			t.Fatal("GPU placement drift accepted")
		}
	}

}

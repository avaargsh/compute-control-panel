package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func candidateTypedJSON(kind, body string) string {
	return strings.Replace(body, "{", fmt.Sprintf(`{"apiVersion":"kueue.x-k8s.io/v1beta2","kind":%q,`, kind), 1)
}

func TestKueueV1Beta2QueueCandidate(t *testing.T) {
	workloads := candidateTypedJSON("WorkloadList", queueWorkloadFixture())
	var list struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal([]byte(workloads), &list); err != nil || len(list.Items) != 1 {
		t.Fatalf("invalid fixture: %v", err)
	}
	workload := candidateTypedJSON("Workload", string(list.Items[0]))
	local := candidateTypedJSON("LocalQueue", queueLocalJSON)
	cluster := candidateTypedJSON("ClusterQueue", queueClusterJSON)
	empty := candidateTypedJSON("WorkloadList", clearedWorkloadList)
	idle := candidateTypedJSON("ClusterQueue", clearedClusterQueue)
	for _, tc := range []struct {
		name   string
		phase  string
		path   string
		read   int
		body   string
		status int
	}{
		{name: "pinned binding and clear"},
		{name: "binding wrong Workload type", phase: "binding", path: "workload", read: 1, body: strings.Replace(workload, "v1beta2", "v1beta1", 1)},
		{name: "binding missing LocalQueue type", phase: "binding", path: "local", read: 1, body: queueLocalJSON},
		{name: "binding wrong ClusterQueue kind on reread", phase: "binding", path: "cluster", read: 2, body: strings.Replace(cluster, `"kind":"ClusterQueue"`, `"kind":"LocalQueue"`, 1)},
		{name: "binding changed LocalQueue mapping", phase: "binding", path: "local", read: 2, body: strings.Replace(local, "cq-a", "cq-b", 1)},
		{name: "clear missing items", phase: "clear", path: "list", read: 1, body: strings.Replace(empty, `,"items":[]`, "", 1)},
		{name: "clear null items", phase: "clear", path: "list", read: 1, body: strings.Replace(empty, "[]", "null", 1)},
		{name: "clear wrong list API", phase: "clear", path: "list", read: 1, body: strings.Replace(empty, "v1beta2", "v1beta1", 1)},
		{name: "clear paginated list", phase: "clear", path: "list", read: 1, body: strings.Replace(empty, `"resourceVersion":"70"`, `"resourceVersion":"70","continue":"next"`, 1)},
		{name: "clear old Workload still present", phase: "clear", path: "list", read: 1, body: workloads},
		{name: "clear same name replacement", phase: "clear", path: "list", read: 1, body: strings.Replace(workloads, "kueue-uid-a", "successor", 1)},
		{name: "clear list changed", phase: "clear", path: "list", read: 2, body: strings.Replace(empty, `"70"`, `"71"`, 1)},
		{name: "clear LocalQueue UID changed", phase: "clear", path: "local", read: 2, body: strings.Replace(local, "local-uid-a", "successor", 1)},
		{name: "clear ClusterQueue UID changed", phase: "clear", path: "cluster", read: 1, body: strings.Replace(idle, "cluster-uid-a", "successor", 1)},
		{name: "clear ClusterQueue still busy", phase: "clear", path: "cluster", read: 1, body: strings.Replace(idle, `"reservingWorkloads":0`, `"reservingWorkloads":1`, 1)},
		{name: "clear missing explicit counters", phase: "clear", path: "cluster", read: 1, body: cluster},
		{name: "clear wrong kind on reread", phase: "clear", path: "cluster", read: 2, body: strings.Replace(idle, "ClusterQueue", "LocalQueue", 1)},
		{name: "clear missing endpoint", phase: "clear", path: "list", read: 1, status: http.StatusNotFound},
		{name: "clear forbidden", phase: "clear", path: "cluster", read: 1, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			phase := "binding"
			reads := map[string]int{}
			var mu sync.Mutex
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				key, body := "", ""
				if r.Method != http.MethodGet {
					t.Errorf("unexpected method %s", r.Method)
					http.Error(w, "read only", http.StatusMethodNotAllowed)
					return
				}
				switch r.URL.Path {
				case "/apis/batch/v1/namespaces/tenant-a/jobs/job-a":
					key, body = "job", testKubeJob
				case "/api/v1/namespaces/tenant-a/pods":
					key, body = "pods", testKubePods
				case "/apis/kueue.x-k8s.io/v1beta2/namespaces/tenant-a/workloads":
					key, body = "list", workloads
					if phase == "clear" {
						body = empty
					}
				case "/apis/kueue.x-k8s.io/v1beta2/namespaces/tenant-a/workloads/kueue-a":
					key, body = "workload", workload
				case "/apis/kueue.x-k8s.io/v1beta2/namespaces/tenant-a/localqueues/lq-a":
					key, body = "local", local
				case "/apis/kueue.x-k8s.io/v1beta2/clusterqueues/cq-a":
					key, body = "cluster", cluster
					if phase == "clear" {
						body = idle
					}
				default:
					t.Errorf("unexpected API path %s (no fallback)", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				reads[key]++
				if phase == tc.phase && key == tc.path && reads[key] == tc.read {
					if tc.status != 0 {
						http.Error(w, "unavailable", tc.status)
						return
					}
					body = tc.body
				}
				fmt.Fprint(w, body)
			}))
			defer server.Close()
			client := server.Client()
			client.Timeout = 3 * time.Second
			candidate, err := NewKueueV1Beta2QueueCandidate(server.URL, client)
			if err != nil {
				t.Fatal(err)
			}
			prior, err := candidate.ReadBinding(context.Background(), pinnedQueueQuery())
			if tc.phase == "binding" {
				if !errors.Is(err, ErrInvalidKueueObservation) || prior != (KueueV1Beta2QueueBindingCandidate{}) {
					t.Fatalf("unsafe binding: %+v %v", prior, err)
				}
				return
			}
			if err != nil || prior.APIVersion != KueueAPIV1Beta2 || prior.Binding.Stage != KueuePodPlaced ||
				prior.Binding.LocalQueue.UID != "local-uid-a" || prior.Binding.ClusterQueue.UID != "cluster-uid-a" {
				t.Fatalf("missing exact binding: %+v %v", prior, err)
			}
			mu.Lock()
			phase, reads = "clear", map[string]int{}
			mu.Unlock()
			wrongAPI := prior
			wrongAPI.APIVersion = KueueAPIV1Beta1
			if got, err := candidate.ReadQuotaCleared(context.Background(), wrongAPI); err == nil || got != (KueueV1Beta2QuotaClearedCandidate{}) {
				t.Fatalf("wrong prior API accepted or read: %+v %v", got, err)
			}
			mu.Lock()
			if len(reads) != 0 {
				t.Error("wrong prior API triggered HTTP reads")
			}
			mu.Unlock()
			got, err := candidate.ReadQuotaCleared(context.Background(), prior)
			mu.Lock()
			defer mu.Unlock()
			if tc.phase == "clear" {
				if !errors.Is(err, ErrInvalidKueueObservation) || got != (KueueV1Beta2QuotaClearedCandidate{}) {
					t.Fatalf("unsafe clear: %+v %v", got, err)
				}
			} else if err != nil || got.APIVersion != KueueAPIV1Beta2 ||
				got.Observation.PreviousWorkload != prior.Binding.Job.KueueWorkload ||
				got.Observation.WorkloadListResourceVersion != "70" ||
				got.Observation.ClusterQueue.UID != "cluster-uid-a" ||
				reads["list"] != 2 || reads["local"] != 2 || reads["cluster"] != 2 {
				t.Fatalf("missing exact clear: %+v %v", got, err)
			}
		})
	}
}

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testPluginResource = "vendor.example/gpu"

func pluginRosterFixture() (KubernetesJobQuery, string, string, string, string) {
	q := KubernetesJobQuery{TenantID: "t", WorkloadID: "w", DesiredGeneration: 1, Namespace: "ns", JobName: "job", ExpectedJobUID: "job-uid"}
	containers := `"containers":[{"name":"model","resources":{"limits":{"vendor.example/gpu":"1"}}},{"name":"sidecar","resources":{"limits":{"vendor.example/gpu":"1"},"requests":{"vendor.example/gpu":"1"}}}]`
	job := `{"apiVersion":"batch/v1","kind":"Job","metadata":{"namespace":"ns","name":"job","uid":"job-uid","resourceVersion":"job-rv","annotations":{"compute-control-panel.io/tenant-id":"t","compute-control-panel.io/workload-id":"w","compute-control-panel.io/desired-generation":"1"}},"spec":{"template":{"spec":{` + containers + `}}}}`
	pod := func(name, uid, node string) string {
		return fmt.Sprintf(`{"metadata":{"namespace":"ns","name":%q,"uid":%q,"resourceVersion":"pod-rv","ownerReferences":[{"apiVersion":"batch/v1","kind":"Job","uid":"job-uid","controller":true}]},"spec":{"nodeName":%q,%s}}`, name, uid, node, containers)
	}
	foreign := `{"metadata":{"namespace":"ns","name":"foreign","uid":"foreign-uid","resourceVersion":"foreign-rv"},"spec":{"nodeName":"node-a","resourceClaims":[{"name":"other"}]}}`
	return q, job, pod("pod-a", "uid-a", "node-a"), pod("pod-b", "uid-b", "node-b"), foreign
}

func pluginPodList(items ...string) string {
	return `{"apiVersion":"v1","kind":"PodList","metadata":{"resourceVersion":"pods-rv"},"items":[` + strings.Join(items, ",") + `]}`
}

func TestReadJobPluginRoster(t *testing.T) {
	q, job, a, b, foreign := pluginRosterFixture()
	good := pluginPodList(b, foreign, a)
	addSpec := func(p, field string) string { return strings.Replace(p, `"spec":{`, `"spec":{`+field+",", 1) }
	addStatus := func(p, field string) string { return strings.TrimSuffix(p, "}") + `,"status":{` + field + `}}` }
	for _, tc := range []struct {
		name, first, after, list, resource string
		want                               bool
	}{
		{"full unlabeled roster", job, job, good, testPluginResource, true},
		{"ordinary init supported", job, job, pluginPodList(addSpec(a, `"initContainers":[{"name":"init","resources":{"limits":{"cpu":"1"}}}]`), b), testPluginResource, true},
		{"job version drift", job, strings.Replace(job, "job-rv", "changed", 1), good, testPluginResource, false},
		{"job UID drift", job, strings.Replace(job, "job-uid", "changed", 1), good, testPluginResource, false},
		{"job foreign tenant", strings.Replace(job, `"t"`, `"other"`, 1), job, good, testPluginResource, false},
		{"job template DRA", strings.Replace(job, `"template":{"spec":{`, `"template":{"spec":{"resourceClaims":[{"name":"claim"}],`, 1), job, good, testPluginResource, false},
		{"job template mixed class", strings.Replace(job, `"vendor.example/gpu":"1"`, `"vendor.example/gpu":"1","other.example/gpu":"1"`, 1), job, good, testPluginResource, false},
		{"missing template", strings.Replace(job, `"template"`, `"notTemplate"`, 1), job, good, testPluginResource, false},
		{"invalid class", job, job, good, "gpu", false},
		{"pagination", job, job, strings.Replace(good, `"resourceVersion":"pods-rv"`, `"resourceVersion":"pods-rv","continue":"next"`, 1), testPluginResource, false},
		{"missing list revision", job, job, strings.Replace(good, "pods-rv", "", 1), testPluginResource, false},
		{"no direct owned Pods", job, job, pluginPodList(foreign), testPluginResource, false},
		{"duplicate Pod UID", job, job, pluginPodList(a, strings.Replace(b, "uid-b", "uid-a", 1)), testPluginResource, false},
		{"foreign namespace", job, job, pluginPodList(a, strings.Replace(foreign, `"ns"`, `"other"`, 1)), testPluginResource, false},
		{"unscheduled owned Pod", job, job, pluginPodList(a, strings.Replace(b, "node-b", "", 1)), testPluginResource, false},
		{"deleting Pod", job, job, pluginPodList(a, strings.Replace(b, `"resourceVersion":"pod-rv"`, `"resourceVersion":"pod-rv","deletionTimestamp":"now"`, 1)), testPluginResource, false},
		{"conflicting label", job, job, pluginPodList(a, strings.Replace(b, `"ownerReferences"`, `"labels":{"batch.kubernetes.io/controller-uid":"other"},"ownerReferences"`, 1)), testPluginResource, false},
		{"non-controller reference", job, job, pluginPodList(a, strings.Replace(b, `"controller":true`, `"controller":false`, 1)), testPluginResource, false},
		{"second controller", job, job, pluginPodList(a, strings.Replace(b, `"ownerReferences":[`, `"ownerReferences":[{"apiVersion":"batch/v1","kind":"Job","uid":"other","controller":true},`, 1)), testPluginResource, false},
		{"label without owner", job, job, pluginPodList(a, strings.Replace(foreign, `"resourceVersion"`, `"labels":{"batch.kubernetes.io/controller-uid":"job-uid"},"resourceVersion"`, 1)), testPluginResource, false},
		{"explicit DRA", job, job, pluginPodList(a, addSpec(b, `"resourceClaims":[{"name":"claim"}]`)), testPluginResource, false},
		{"container DRA", job, job, pluginPodList(a, strings.Replace(b, `"resources":{`, `"resources":{"claims":[{"name":"claim"}],`, 1)), testPluginResource, false},
		{"init DRA", job, job, pluginPodList(a, addSpec(b, `"initContainers":[{"name":"init","resources":{"claims":[{"name":"claim"}]}}]`)), testPluginResource, false},
		{"ephemeral DRA", job, job, pluginPodList(a, addSpec(b, `"ephemeralContainers":[{"name":"debug","resources":{"claims":[{"name":"claim"}]}}]`)), testPluginResource, false},
		{"pod-level DRA", job, job, pluginPodList(a, addSpec(b, `"resources":{"claims":[{"name":"claim"}]}`)), testPluginResource, false},
		{"DRA status", job, job, pluginPodList(a, addStatus(b, `"resourceClaimStatuses":[{"name":"claim","resourceClaimName":"generated"}]`)), testPluginResource, false},
		{"DRA extended status", job, job, pluginPodList(a, addStatus(b, `"extendedResourceClaimStatus":{"resourceClaimName":"generated"}`)), testPluginResource, false},
		{"DRA node allocatable status", job, job, pluginPodList(a, addStatus(b, `"nodeAllocatableResourceClaimStatuses":[{"resourceClaimName":"generated"}]`)), testPluginResource, false},
		{"DRA container allocated status", job, job, pluginPodList(a, addStatus(b, `"containerStatuses":[{"allocatedResourcesStatus":[{"name":"claim:generated/request"}]}]`)), testPluginResource, false},
		{"GPU init", job, job, pluginPodList(a, addSpec(b, `"initContainers":[{"name":"init","resources":{"limits":{"vendor.example/gpu":"1"}}}]`)), testPluginResource, false},
		{"pod-level GPU", job, job, pluginPodList(a, addSpec(b, `"resources":{"limits":{"vendor.example/gpu":"1"}}`)), testPluginResource, false},
		{"mixed class", job, job, pluginPodList(a, strings.Replace(b, `"vendor.example/gpu":"1"`, `"vendor.example/gpu":"1","other.example/gpu":"1"`, 1)), testPluginResource, false},
		{"quantity mismatch", job, job, pluginPodList(a, strings.Replace(b, `"vendor.example/gpu":"1"`, `"vendor.example/gpu":"2"`, 1)), testPluginResource, false},
		{"fractional quantity", job, job, pluginPodList(a, strings.Replace(b, `"vendor.example/gpu":"1"`, `"vendor.example/gpu":"1000m"`, 1)), testPluginResource, false},
		{"no GPU", job, job, pluginPodList(a, strings.ReplaceAll(b, testPluginResource, "cpu")), testPluginResource, false},
		{"duplicate container", job, job, pluginPodList(a, strings.Replace(b, `"sidecar"`, `"model"`, 1)), testPluginResource, false},
		{"wrong request", job, job, pluginPodList(a, strings.Replace(b, `"requests":{"vendor.example/gpu":"1"}`, `"requests":{"vendor.example/gpu":"2"}`, 1)), testPluginResource, false},
		{"too many members", job, job, func() string {
			items := []string{}
			for i := 0; i <= MaxJobPluginMembers; i++ {
				items = append(items, strings.NewReplacer("pod-a", fmt.Sprintf("p-%d", i), "uid-a", fmt.Sprintf("u-%d", i)).Replace(a))
			}
			return pluginPodList(items...)
		}(), testPluginResource, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var jobs, lists atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RawQuery != "" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					http.Error(w, "denied", 400)
					return
				}
				switch r.URL.Path {
				case "/apis/batch/v1/namespaces/ns/jobs/job":
					if jobs.Add(1) == 1 {
						fmt.Fprint(w, tc.first)
					} else {
						fmt.Fprint(w, tc.after)
					}
				case "/api/v1/namespaces/ns/pods":
					lists.Add(1)
					fmt.Fprint(w, tc.list)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			client := srv.Client()
			client.Timeout = 2 * time.Second
			reader, err := NewKubernetesObservationReader(srv.URL, client)
			if err != nil {
				t.Fatal(err)
			}
			got, err := reader.ReadJobPluginRoster(context.Background(), q, tc.resource)
			if tc.want {
				if err != nil || len(got.Members) != 2 || got.Members[0].Pod.UID != "uid-a" || got.Members[1].NodeName != "node-b" ||
					!reflect.DeepEqual(got.Members[0].Demand, []JobPluginContainerDemand{{"model", 1}, {"sidecar", 1}}) || jobs.Load() != 2 || lists.Load() != 1 {
					t.Fatalf("roster=%+v err=%v jobs=%d lists=%d", got, err, jobs.Load(), lists.Load())
				}
			} else if err == nil || !reflect.DeepEqual(got, JobPluginRoster{}) {
				t.Fatalf("unsafe roster %+v %v", got, err)
			}
			if strings.HasPrefix(tc.name, "job template") && jobs.Load() != 1 {
				t.Fatal("invalid template reached second Job read")
			}
		})
	}
}

func TestPluginRosterDemandBound(t *testing.T) {
	_, _, a, _, _ := pluginRosterFixture()
	var p pluginRosterPod
	if err := json.Unmarshal([]byte(strings.Replace(a, `"vendor.example/gpu":"1"`, `"vendor.example/gpu":"128"`, 1)), &p); err != nil {
		t.Fatal(err)
	}
	if got, ok := pluginRosterDemand(p.Spec, testPluginResource); ok || got != nil {
		t.Fatal("over-limit demand accepted")
	}
}

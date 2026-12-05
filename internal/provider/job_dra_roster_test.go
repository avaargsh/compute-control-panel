package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestReadJobDRAClaimRoster(t *testing.T) {
	q := KubernetesJobQuery{TenantID: "t", WorkloadID: "w", DesiredGeneration: 1, Namespace: "ns", JobName: "job", ExpectedJobUID: "job-uid"}
	job := `{"apiVersion":"batch/v1","kind":"Job","metadata":{"namespace":"ns","name":"job","uid":"job-uid","resourceVersion":"job-rv","annotations":{"compute-control-panel.io/tenant-id":"t","compute-control-panel.io/workload-id":"w","compute-control-panel.io/desired-generation":"1"}}}`
	pod := func(name, uid, node, claim string) string {
		return fmt.Sprintf(`{"metadata":{"namespace":"ns","name":%q,"uid":%q,"resourceVersion":"pod-rv","ownerReferences":[{"apiVersion":"batch/v1","kind":"Job","uid":"job-uid","controller":true}]},"spec":{"nodeName":%q,"resourceClaims":[{"name":"gpu","resourceClaimTemplateName":"template"}],"containers":[{"name":"model","resources":{"claims":[{"name":"gpu"}]}}]},"status":{"resourceClaimStatuses":[{"name":"gpu","resourceClaimName":%q}]}}`, name, uid, node, claim)
	}
	a, b := pod("pod-a", "uid-a", "node-a", "claim-a"), pod("pod-b", "uid-b", "node-b", "claim-b")
	foreign := `{"metadata":{"namespace":"ns","name":"foreign","uid":"foreign-uid","resourceVersion":"other"}}`
	list := func(items string) string {
		return `{"apiVersion":"v1","kind":"PodList","metadata":{"resourceVersion":"pods-rv"},"items":[` + items + `]}`
	}
	good := list(b + "," + foreign + "," + a)
	for _, tc := range []struct {
		name, first, after, body string
		want                     bool
	}{
		{"full roster without labels", job, job, good, true},
		{"job replacement", job, strings.Replace(job, "job-uid", "successor", 1), good, false},
		{"job version drift", job, strings.Replace(job, "job-rv", "rv2", 1), good, false},
		{"foreign job", strings.Replace(job, `"t"`, `"other"`, 1), job, good, false},
		{"job deletion", strings.Replace(job, `"resourceVersion":"job-rv"`, `"resourceVersion":"job-rv","deletionTimestamp":"now"`, 1), job, good, false},
		{"pagination", job, job, strings.Replace(good, `"resourceVersion":"pods-rv"`, `"resourceVersion":"pods-rv","continue":"more"`, 1), false},
		{"missing list RV", job, job, strings.Replace(good, "pods-rv", "", 1), false},
		{"wrong list kind", job, job, strings.Replace(good, "PodList", "ServiceList", 1), false},
		{"empty roster", job, job, list(foreign), false},
		{"nil items", job, job, `{"apiVersion":"v1","kind":"PodList","metadata":{"resourceVersion":"pods-rv"},"items":null}`, false},
		{"duplicate pod", job, job, list(a + "," + a), false},
		{"duplicate claim name", job, job, list(a + "," + strings.Replace(b, "claim-b", "claim-a", 1)), false},
		{"unscheduled owned pod", job, job, list(a + "," + strings.Replace(b, "node-b", "", 1)), false},
		{"unresolved claim", job, job, list(strings.Replace(a, `"resourceClaimName":"claim-a"`, `"resourceClaimName":""`, 1)), false},
		{"mixed unsupported pod", job, job, list(a + "," + strings.Replace(b, `[{"name":"gpu","resourceClaimTemplateName":"template"}]`, `[]`, 1)), false},
		{"owned pod deleting", job, job, list(strings.Replace(a, `"resourceVersion":"pod-rv"`, `"resourceVersion":"pod-rv","deletionTimestamp":"now"`, 1)), false},
		{"foreign namespace", job, job, list(a + "," + strings.Replace(foreign, `"ns"`, `"other"`, 1)), false},
		{"conflicting label", job, job, list(strings.Replace(a, `"ownerReferences"`, `"labels":{"batch.kubernetes.io/controller-uid":"successor"},"ownerReferences"`, 1)), false},
		{"non-controller Job reference", job, job, list(a + "," + strings.Replace(b, `"controller":true`, `"controller":false`, 1)), false},
		{"too many members", job, job, func() string {
			v := []string{}
			for i := 0; i <= MaxJobDRAClaimMembers; i++ {
				v = append(v, pod(fmt.Sprintf("p-%d", i), fmt.Sprintf("u-%d", i), "node", fmt.Sprintf("c-%d", i)))
			}
			return list(strings.Join(v, ","))
		}(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var jobs, lists atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RawQuery != "" {
					t.Errorf("unexpected method/filter: %s %s", r.Method, r.URL)
					http.Error(w, "no", 400)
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
					fmt.Fprint(w, tc.body)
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
			got, err := reader.ReadJobDRAClaimRoster(context.Background(), q)
			if tc.want {
				if err != nil || got.Job.UID != "job-uid" || got.PodListResourceVersion != "pods-rv" || len(got.Members) != 2 ||
					got.Members[0].Pod.UID != "uid-a" || got.Members[1].ClaimName != "claim-b" || jobs.Load() != 2 || lists.Load() != 1 {
					t.Fatalf("roster=%+v err=%v jobs=%d lists=%d", got, err, jobs.Load(), lists.Load())
				}
			} else if err == nil || !reflect.DeepEqual(got, JobDRAClaimRoster{}) {
				t.Fatalf("unsafe roster %+v %v", got, err)
			}
		})
	}
}

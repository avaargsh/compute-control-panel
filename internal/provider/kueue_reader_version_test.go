package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPinnedKueueV1Beta2Observation(t *testing.T) {
	valid := strings.Replace(testKueueWorkloads, "{", `{"apiVersion":"kueue.x-k8s.io/v1beta2","kind":"WorkloadList",`, 1)
	for _, tc := range []struct {
		name, body string
		status     int
		ok         bool
	}{
		{"pinned typed list", valid, http.StatusOK, true},
		{"wrong version", strings.Replace(valid, "v1beta2", "v1beta1", 1), http.StatusOK, false},
		{"wrong kind", strings.Replace(valid, "WorkloadList", "PodList", 1), http.StatusOK, false},
		{"missing envelope", testKueueWorkloads, http.StatusOK, false},
		{"missing items", `{"apiVersion":"kueue.x-k8s.io/v1beta2","kind":"WorkloadList","metadata":{"resourceVersion":"21"}}`, http.StatusOK, false},
		{"null items", `{"apiVersion":"kueue.x-k8s.io/v1beta2","kind":"WorkloadList","metadata":{"resourceVersion":"21"},"items":null}`, http.StatusOK, false},
		{"wrong item namespace", strings.Replace(valid, `"namespace":"tenant-a"`, `"namespace":"other"`, 1), http.StatusOK, false},
		{"missing revision", strings.Replace(valid, `"resourceVersion":"21"`, `"resourceVersion":""`, 1), http.StatusOK, false},
		{"partial page", strings.Replace(valid, `"resourceVersion":"21"`, `"resourceVersion":"21","continue":"next"`, 1), http.StatusOK, false},
		{"wrong item version", strings.Replace(valid, `"items":[{`, `"items":[{"apiVersion":"kueue.x-k8s.io/v1beta1",`, 1), http.StatusOK, false},
		{"unsupported endpoint", "", http.StatusNotFound, false},
		{"denied endpoint", "", http.StatusForbidden, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var listReads, unexpected atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					unexpected.Add(1)
					http.Error(w, "read only", http.StatusMethodNotAllowed)
					return
				}
				switch r.URL.Path {
				case "/apis/batch/v1/namespaces/tenant-a/jobs/job-a":
					fmt.Fprint(w, testKubeJob)
				case "/apis/kueue.x-k8s.io/v1beta2/namespaces/tenant-a/workloads":
					listReads.Add(1)
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.body)
				case "/api/v1/namespaces/tenant-a/pods":
					fmt.Fprint(w, testKubePods)
				default:
					unexpected.Add(1)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			client := server.Client()
			client.Timeout = time.Second
			reader, err := NewKueueObservationCollectorForVersion(server.URL, client, KueueAPIV1Beta2)
			if err != nil {
				t.Fatal(err)
			}
			if _, exposed := reader.(*KubernetesObservationReader); exposed {
				t.Fatal("versioned collector exposed the complete release reader")
			}
			got, err := reader.Collect(context.Background(), observedJobQuery())
			if tc.ok {
				if err != nil || got.Stage != KueuePodPlaced ||
					got.Provenance.AdapterVersion != "kueue-v1beta2-single-pod-v1" ||
					got.Provenance.Source != "kubernetes-https-readonly-unattested" {
					t.Fatalf("versioned candidate observation=%+v err=%v", got, err)
				}
			} else if err == nil || got.Stage != KueueUnproven || errors.Is(err, errKubernetesObjectNotFound) {
				t.Fatalf("invalid/unserved version was not rejected safely: %+v err=%v", got, err)
			}
			if listReads.Load() != 1 || unexpected.Load() != 0 {
				t.Fatalf("unexpected retry/fallback: list=%d other=%d", listReads.Load(), unexpected.Load())
			}
		})
	}
}

func TestKueueAPIVersionRequiresExplicitAllowlistedPin(t *testing.T) {
	for _, version := range []string{"", "v1", "v1beta3", " v1beta2", "v1beta2/../v1beta1"} {
		if _, err := NewKueueObservationCollectorForVersion("https://cluster.example", &http.Client{Timeout: time.Second}, version); err == nil {
			t.Fatalf("accepted API version %q", version)
		}
	}
	reader, err := NewKubernetesObservationReader("https://cluster.example", &http.Client{Timeout: time.Second})
	if err != nil || reader.kueueAPIVersion != KueueAPIV1Beta1 {
		t.Fatalf("legacy constructor changed: %v", err)
	}
}

func TestKueueV1Beta2CandidateCannotReadReleaseOrQueueAuthority(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected read", http.StatusInternalServerError)
	}))
	defer server.Close()
	client := server.Client()
	client.Timeout = time.Second
	reader, err := newKubernetesObservationReaderForVersion(server.URL, client, KueueAPIV1Beta2)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err = reader.ObserveQueueBinding(ctx, pinnedQueueQuery()); !errors.Is(err, ErrInvalidKueueObservation) {
		t.Fatalf("unexpected binding result: %v", err)
	}
	if _, err = reader.ObserveKueueQuotaCleared(ctx, previousReservedQueue()); !errors.Is(err, ErrInvalidKueueObservation) {
		t.Fatalf("unexpected quota cleared result: %v", err)
	}
	query := PDJobSetQuery{
		TenantID: "tenant-a", WorkloadID: "workload-a", IntentID: strings.Repeat("a", 64),
		Generation: 1, Namespace: "tenant-a", JobSetName: "jobset-a", JobSetUID: "jobset-uid",
		KueueName: "wl-a", KueueUID: "wl-uid", LocalQueue: "lq-a", ClusterQueue: "cq-a",
		GPUResource: "example.com/gpu", Prefill: PDPhaseQuota{Replicas: 1, GPUsPerReplica: 1},
		Decode: PDPhaseQuota{Replicas: 1, GPUsPerReplica: 1},
	}
	if err := query.validate(); err != nil {
		t.Fatal(err)
	}
	if _, err = reader.ObservePairedPDAdmission(ctx, query); !errors.Is(err, ErrInvalidKueueObservation) {
		t.Fatalf("unexpected paired admission result: %v", err)
	}
	if _, stage, err := reader.observeJob(ctx, observedJobQuery(), &Request{}); !errors.Is(err, ErrInvalidKueueObservation) || stage != KueueUnproven {
		t.Fatalf("unexpected facility signing path result: stage=%v err=%v", stage, err)
	}
	if requests.Load() != 0 {
		t.Fatalf("candidate performed %d authority reads", requests.Load())
	}
}

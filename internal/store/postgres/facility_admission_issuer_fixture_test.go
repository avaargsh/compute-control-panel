package postgres

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// Exercise the exact issuer constructor with a durable PostgreSQL pin and
// real HTTPS requests. The API responses are synthetic native Kubernetes
// representations, not a live controller or a physical placement proof.
func exerciseFacilityAdmissionIssuer(t *testing.T, ctx context.Context, binding *provider.PostgresKueueJobBindingStore, create operation.Operation, e provider.KueueJobEvidence, cluster string, privateKey ed25519.PrivateKey) provider.SignedFacilityAdmissionObservation {
	t.Helper()
	var mode, expectedToken atomic.Value
	mode.Store("valid")
	expectedToken.Store("fixture-token-a")
	var reads, jobReads, workloadReads atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		if r.Method != http.MethodGet {
			t.Errorf("issuer attempted API mutation: %s", r.Method)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+expectedToken.Load().(string) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		scenario := mode.Load().(string)
		ns := e.Job.Namespace
		switch r.URL.Path {
		case "/apis/batch/v1/namespaces/" + ns + "/jobs/" + e.Job.Name:
			count := jobReads.Add(1)
			annotations := map[string]string{
				"compute-control-panel.io/tenant-id":          create.TenantID,
				"compute-control-panel.io/workload-id":        create.WorkloadID,
				"compute-control-panel.io/desired-generation": strconv.FormatUint(create.Generation, 10),
				"compute-control-panel.io/operation-id":       create.ID,
				"compute-control-panel.io/provider-id":        create.ProviderID,
				"compute-control-panel.io/request-digest":     create.RequestDigest,
				"compute-control-panel.io/idempotency-key":    create.IdempotencyKey,
			}
			if scenario == "annotation" {
				annotations["compute-control-panel.io/request-digest"] = "sha256:" + strings.Repeat("f", 64)
			}
			metadata := map[string]any{"name": e.Job.Name, "namespace": ns, "uid": e.Job.UID, "resourceVersion": e.Job.ResourceVersion, "annotations": annotations}
			if scenario == "job-replaced" {
				metadata["uid"] = "successor-job"
			}
			if scenario == "job-changed" && count > 1 {
				metadata["resourceVersion"] = "changed-job-version"
			}
			if scenario == "job-terminating" {
				metadata["deletionTimestamp"] = "2026-12-05T00:00:00Z"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"metadata": metadata, "spec": map[string]any{"suspend": scenario != "unsuspended"}})
		case "/apis/kueue.x-k8s.io/v1beta1/namespaces/" + ns + "/workloads":
			count := workloadReads.Add(1)
			metadata := map[string]any{
				"name": e.KueueWorkload.Name, "namespace": ns, "uid": e.KueueWorkload.UID, "resourceVersion": e.KueueWorkload.ResourceVersion,
				"ownerReferences": []map[string]any{{"apiVersion": "batch/v1", "kind": "Job", "uid": e.Job.UID, "controller": true}},
			}
			switch scenario {
			case "workload-changed":
				if count > 1 {
					metadata["resourceVersion"] = "changed-workload-version"
				}
			case "workload-replaced":
				if count > 1 {
					metadata["uid"] = "successor-workload"
				}
			case "workload-terminating":
				metadata["deletionTimestamp"] = "2026-12-05T00:00:00Z"
			case "partial":
				_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{"continue": "next"}, "items": []any{}})
				return
			}
			status := map[string]any{
				"admission": map[string]any{
					"clusterQueue": e.KueueClusterQueue, "podSetAssignments": json.RawMessage(e.KueuePodSetAssignmentsJSON),
				},
				"admissionChecks": json.RawMessage(e.KueueAdmissionChecksJSON),
				"conditions": []map[string]any{
					{"type": "QuotaReserved", "status": "True", "reason": "QuotaReserved"},
					{"type": "Admitted", "status": "False", "reason": "AdmissionCheckPending"},
				},
			}
			if scenario == "not-pending" {
				status["admissionChecks"] = []map[string]any{{"name": "ccp-facility", "state": "Ready"}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"metadata": metadata, "status": status}}})
		case "/api/v1/namespaces/" + ns + "/pods":
			if r.URL.RawQuery != "" {
				t.Errorf("issuer used a filtered Pod list: %s", r.URL.RawQuery)
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			switch scenario {
			case "pod-exists":
				// The owner UID persists even when the controller label is missing.
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{
					"metadata": map[string]any{"namespace": ns, "name": "owned-pod", "uid": "pod-uid", "resourceVersion": "100",
						"ownerReferences": []map[string]any{{"apiVersion": "batch/v1", "kind": "Job", "uid": e.Job.UID, "controller": true}}},
				}}})
			case "missing-pod-list":
				_ = json.NewEncoder(w).Encode(map[string]any{})
			case "unrelated-pod":
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{
					"metadata": map[string]any{"namespace": ns, "name": "other-pod", "uid": "other-uid", "resourceVersion": "100"},
				}}})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
			}
		default:
			t.Errorf("unexpected API request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	caPath, tokenPath := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "token")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenPath, []byte("fixture-token-a"), 0600); err != nil {
		t.Fatal(err)
	}
	policy := provider.FacilityAdmissionSourcePolicy{
		TenantID: create.TenantID, ProviderID: create.ProviderID, ClusterScope: cluster, Namespace: e.Job.Namespace,
		SourceID: "fixture-collector", KeyID: "key-1", CheckName: "ccp-facility", ClusterQueue: e.KueueClusterQueue,
		PublicKey: privateKey.Public().(ed25519.PublicKey), ValidFrom: time.Now().Add(-time.Minute),
		ValidUntil: time.Now().Add(time.Minute), MaximumAge: 2 * time.Second,
	}
	issuer, err := provider.NewServiceAccountFacilityAdmissionIssuer(srv.URL, caPath, tokenPath, policy, privateKey, binding)
	if err != nil {
		t.Fatal(err)
	}
	issue := func(scenario string, op operation.Operation, want bool) provider.SignedFacilityAdmissionObservation {
		t.Helper()
		mode.Store(scenario)
		reads.Store(0)
		jobReads.Store(0)
		workloadReads.Store(0)
		signed, err := issuer.IssueCreate(ctx, op)
		if want {
			if err != nil || len(signed.Signature) != ed25519.SignatureSize || reads.Load() != 5 ||
				signed.Observation.Evidence.Job != e.Job || signed.Observation.Evidence.KueueWorkload != e.KueueWorkload ||
				signed.Observation.CreateOperationID != create.ID || signed.Observation.AllocationID != create.AllocationID ||
				provider.VerifyFacilityAdmissionSource(signed, policy, time.Now().UTC()) != nil {
				t.Fatalf("exact signed HTTPS observation failed: reads=%d err=%v signed=%+v", reads.Load(), err, signed)
			}
		} else if err == nil || len(signed.Signature) != 0 || signed.Observation != (provider.FacilityAdmissionObservation{}) {
			t.Fatalf("issuer signed denied scenario %s: err=%v", scenario, err)
		}
		return signed
	}
	issue("valid", create, true)
	issue("unrelated-pod", create, true)
	bad := create
	bad.ID = "missing-create-pin"
	issue("valid", bad, false)
	if reads.Load() != 0 {
		t.Fatal("unbound CREATE caused Kubernetes reads")
	}
	bad = create
	bad.ProviderResourceUID = "different-uid"
	issue("valid", bad, false)
	if reads.Load() != 0 {
		t.Fatal("inconsistent pinned UID caused Kubernetes reads")
	}
	bad = create
	bad.RequestDigest = "sha256:" + strings.Repeat("f", 64)
	issue("valid", bad, false)
	if reads.Load() != 0 {
		t.Fatal("wrong CREATE request digest caused Kubernetes reads")
	}
	for _, scenario := range []string{"annotation", "job-replaced", "job-changed", "job-terminating", "unsuspended",
		"workload-changed", "workload-replaced", "workload-terminating", "partial", "not-pending", "pod-exists", "missing-pod-list"} {
		issue(scenario, create, false)
	}
	// A lost or rejected credential is not a cached observation. Restore a
	// rotated token and issue a fresh envelope through the existing transport.
	expectedToken.Store("fixture-token-b")
	issue("valid", create, false)
	if err := os.Remove(tokenPath); err != nil {
		t.Fatal(err)
	}
	issue("valid", create, false)
	if err := os.WriteFile(tokenPath, []byte("fixture-token-b"), 0600); err != nil {
		t.Fatal(err)
	}
	return issue("valid", create, true)
}

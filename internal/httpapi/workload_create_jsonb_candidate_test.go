package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestWorkloadCreateJSONBIntentRoundTripCandidate(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("disposable PostgreSQL required")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	repo, err := postgres.NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	suffix, err := (cryptoWorkloadIDGenerator{}).NewID("wakeup-interop")
	if err != nil {
		t.Fatal(err)
	}
	principal, authorizer, selector, _ := newAcceptanceFixture()
	principal.TenantID = suffix
	principal.ProjectIDs = []string{"project-int-1"}
	selector.selection.ProviderID = suffix
	if _, created, err := repo.RegisterProvider(ctx, postgres.ProviderRegistration{
		ProviderID: suffix, ClusterScope: "fixture", AdapterSource: "fixture", AdapterVersion: "v1",
		CapabilityDigest: "sha256:" + strings.Repeat("a", 64),
	}); err != nil || !created {
		t.Fatalf("fixture register created=%t err=%v", created, err)
	}
	handler, err := NewWorkloadCreateHandler(WorkloadCreateDependencies{
		Authenticator: testPrincipalAuthenticator{principal: principal}, Authorizer: authorizer,
		ProviderSelector: selector, Repository: repo,
	})
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"api_version":"compute.platform/v1","project_id":"project-int-1","owner_ref":{"service":"agent-runtime","resource_type":"run","resource_id":"run-1"},"resources":{"cpu":"2","memory":"4Gi","accelerators":[{"vendor":"nvidia","model":"H100","count":2}]},"constraints":{"pool_selector":{"z":"2","a":"1"},"max_duration_seconds":120}}`)
	_, normalized, digest, err := postgres.DecodeWorkloadCreate(body)
	if err != nil {
		t.Fatal(err)
	}
	resp := performCreate(handler, string(body), "key")
	if resp.Code != http.StatusAccepted {
		t.Fatalf("accept failed: %d %s", resp.Code, resp.Body)
	}
	var receipt workloadAcceptedResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	var stored []byte
	var eventID string
	if err := db.QueryRowContext(ctx, "SELECT normalized_request::text FROM public.compute_workloads WHERE tenant_id=$1 AND workload_id=$2", principal.TenantID, receipt.WorkloadID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT event_id FROM public.compute_outbox_events WHERE tenant_id=$1 AND aggregate_id=$2 AND event_type='compute.operation.pending.v1'`, principal.TenantID, receipt.ComputeOperationID).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	accepted, err := repo.GetAcceptedCreateWakeup(ctx, principal.TenantID, eventID)
	if err != nil || accepted.Acceptance.Operation.ID != receipt.ComputeOperationID ||
		accepted.Acceptance.Workload.RequestDigest != digest ||
		accepted.Acceptance.Allocation.AllocationID != receipt.AllocationID ||
		accepted.Intent.Resources == nil || len(accepted.Intent.Resources.Accelerators) != 1 || accepted.Intent.Resources.Accelerators[0].Count != 2 ||
		accepted.Intent.Authorization != nil {
		t.Fatalf("resolve actual accepted CREATE: %+v %v", accepted, err)
	}
	rawDigest, err := postgres.DigestRequest(stored)
	if err != nil {
		t.Fatal(err)
	}
	if rawDigest == digest || bytes.Equal(stored, normalized) {
		t.Fatal("negative control: real JSONB should change byte serialization")
	}
	restored, renormalized, recoveredDigest, err := postgres.DecodeWorkloadCreate(stored)
	if err != nil || recoveredDigest != digest || !bytes.Equal(renormalized, normalized) ||
		restored.Resources == nil || len(restored.Resources.Accelerators) != 1 || restored.Resources.Accelerators[0].Count != 2 {
		t.Fatalf("typed reconstruction mismatch: %v", err)
	}
	replay := performCreate(handler, string(body), "key")
	if replay.Code != http.StatusAccepted || replay.Body.String() != resp.Body.String() || selector.calls != 1 {
		t.Fatalf("unexpected accepted replay status=%d selection_calls=%d", replay.Code, selector.calls)
	}
	t.Log("handler_202=true pg_real=true same_event_resolved=true resolver_typed_gpu_spec=true replay_same=true postgres_jsonb_bytes_changed=true typed_v1_digest_restored=true gpu_count=2 fixture_auth_and_selection=true provider_execution=false")
}

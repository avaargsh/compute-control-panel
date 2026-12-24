package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

// Test-only source observation via existing reconcile fixture: no provider
// called, no physical resource or permission implied.
func TestAcceptedDeleteCallerCandidatePG(t *testing.T) {
	db := openIntegrationDB(t)
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	a, p := acceptDeleteFixture(t, r, ctx, true)
	p.Caller = AcceptedCaller{Subject: "spiffe://cluster.local/ns/agent-runtime/sa/first"}
	p.RequestKey = "delete-caller-" + randomSuffix(t)
	p.Operation.IdempotencyKey = DeleteOperationIdempotencyKey(p.Operation.TenantID, p.RequestKey)
	p.Caller.RequestDigest, err = scopedDeleteRequestDigest(p.Scope, p.Operation)
	if err != nil {
		t.Fatal(err)
	}
	source, err := scanOperation(db.QueryRowContext(ctx, "SELECT "+operationColumns+" FROM public.compute_operations WHERE tenant_id=$1 AND compute_operation_id=$2", a.Workload.TenantID, p.CreateOperationID))
	if err != nil {
		t.Fatal(err)
	}
	p.Operation.RequestDigest, err = DeleteOperationIntentDigest(p.Caller.RequestDigest, source)
	if err != nil {
		t.Fatal(err)
	}
	invalid := p
	invalid.Caller.RequestDigest = "sha256:" + strings.Repeat("d", 64)
	if _, created, err := r.AcceptWorkloadDelete(ctx, invalid); created || !errors.Is(err, operation.ErrInvalid) {
		t.Fatalf("bad digest=%v %v", created, err)
	}
	bad := p
	bad.OperationEventID = a.OperationEventID
	if _, created, err := r.AcceptWorkloadDelete(ctx, bad); created || err == nil {
		t.Fatalf("outbox rollback=%v %v", created, err)
	}
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM public.compute_operations WHERE tenant_id=$1 AND compute_operation_id=$2", p.Operation.TenantID, p.Operation.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial operation=%d %v", count, err)
	}
	got, created, err := r.AcceptWorkloadDelete(ctx, p)
	if err != nil || !created {
		t.Fatalf("accept %v %v", created, err)
	}
	replay := p
	replay.Caller.Subject = "spiffe://cluster.local/ns/agent-runtime/sa/other"
	if o, created, err := r.AcceptWorkloadDelete(ctx, replay); created || err != nil || o.ID != got.ID {
		t.Fatalf("replay %v %v", created, err)
	}
	c, err := r.ReadAcceptedCallerCandidate(ctx, p.Operation.TenantID, p.OperationEventID, operation.Delete)
	if err != nil || c != p.Caller {
		t.Fatalf("caller %v %v", c, err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE public.compute_operations SET accepted_caller_subject=NULL,accepted_request_digest=NULL WHERE tenant_id=$1 AND compute_operation_id=$2", p.Operation.TenantID, got.ID); err == nil {
		t.Fatal("deletion of provenance accepted")
	}
	if _, err := db.ExecContext(ctx, "UPDATE public.compute_operations SET accepted_caller_subject=$1,accepted_request_digest=$2 WHERE tenant_id=$3 AND compute_operation_id=$4", p.Caller.Subject, p.Caller.RequestDigest, a.Workload.TenantID, a.Operation.ID); err == nil {
		t.Fatal("historical backfill accepted")
	}
	// Missing provenance on a valid ordinary CREATE: read-only resolution still
	// available, protected provenance candidate fails closed.
	a2 := newCreateWakeupFixture(t, r, ctx, nil)
	if _, err := r.ReadAcceptedCallerCandidate(ctx, a2.Workload.TenantID, a2.OperationEventID, operation.Create); !errors.Is(err, ErrAcceptedCallerMissing) {
		t.Fatalf("legacy caller lookup: %v", err)
	}
}

func TestAcceptedCreateCallerCandidateConcurrentPG(t *testing.T) {
	db := openIntegrationDB(t)
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	p := registeredAcceptanceFixture(t, r, ctx, "tenant-caller-race-"+randomSuffix(t), "key-"+randomSuffix(t), "unused", "event-create-"+randomSuffix(t))
	p.Workload.NormalizedRequest = json.RawMessage(`{"api_version":"compute.platform/v1","project_id":"project-int-1","owner_ref":{"service":"agent-runtime","resource_type":"run","resource_id":"run-int-1"},"resources":{"cpu":"2","memory":"4Gi","accelerators":[{"vendor":"nvidia","model":"H100","count":2}]}}`)
	p.Workload.RequestDigest = testDigest(p.Workload.NormalizedRequest)
	p.Operation.IdempotencyKey = CreateOperationIdempotencyKey(p.Workload.TenantID, p.Workload.IdempotencyKey)
	p.Operation.RequestDigest, err = CreateOperationIntentDigest(p.Workload.RequestDigest)
	if err != nil {
		t.Fatal(err)
	}
	p.Caller = AcceptedCaller{Subject: "spiffe://cluster.local/ns/agent-runtime/sa/a", RequestDigest: p.Workload.RequestDigest}
	q := p
	q.Caller.Subject = "spiffe://cluster.local/ns/agent-runtime/sa/b"
	params := []AcceptWorkloadParams{p, q}
	var created [2]bool
	var errs [2]error
	var results [2]WorkloadAcceptance
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range params {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], created[i], errs[i] = r.AcceptWorkload(ctx, params[i])
		}(i)
	}
	close(start)
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || created[0] == created[1] || results[0].Operation.ID != results[1].Operation.ID {
		t.Fatalf("one winner required: %v %v", created, errs)
	}
	winner := 0
	if created[1] {
		winner = 1
	}
	c, err := r.ReadAcceptedCallerCandidate(ctx, p.Workload.TenantID, p.OperationEventID, operation.Create)
	if err != nil || c != params[winner].Caller {
		t.Fatalf("winner caller=%+v %v", c, err)
	}
	fail := registeredAcceptanceFixture(t, r, ctx, p.Workload.TenantID, "rollback-"+randomSuffix(t), "unused", p.OperationEventID)
	fail.Workload.NormalizedRequest = p.Workload.NormalizedRequest
	fail.Workload.RequestDigest = p.Workload.RequestDigest
	fail.Operation.RequestDigest = p.Operation.RequestDigest
	fail.Operation.IdempotencyKey = CreateOperationIdempotencyKey(fail.Workload.TenantID, fail.Workload.IdempotencyKey)
	fail.Caller = p.Caller
	if _, created, err := r.AcceptWorkload(ctx, fail); created || err == nil {
		t.Fatalf("expected duplicate event rollback %v %v", created, err)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_operations WHERE compute_operation_id=$1`, fail.Operation.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial operation %d %v", count, err)
	}
}

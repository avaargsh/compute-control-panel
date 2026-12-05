package postgres

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestThermalShadowReleaseRejectsUnscopedInput(t *testing.T) {
	_, err := recordThermalShadowReleaseTx(context.Background(), nil, observation.ThermalAllocationScope{}, "", nil, provider.ReleaseEvidenceCandidate{}, provider.SignedDRAUnprepare{})
	if !errors.Is(err, ErrThermalShadowReleaseUnproven) {
		t.Fatal(err)
	}
}

func TestThermalShadowAbsenceMatchesExactObservation(t *testing.T) {
	clock := time.Now().UTC()
	a := operation.Observation{OperationID: "delete-a", TenantID: "tenant-a", Result: operation.TargetAbsent, ObservedAt: clock, ResourceVersion: "rv1"}
	b := a
	b.ObservedAt = clock.In(time.FixedZone("site", 8*3600))
	if !sameThermalAbsence(a, b) {
		t.Fatal("same observation instant not matched")
	}
	b.ResourceVersion = "rv2"
	if sameThermalAbsence(a, b) {
		t.Fatal("changed absence accepted")
	}
	b = a
	b.ObservedAt = clock.Add(time.Nanosecond)
	if sameThermalAbsence(a, b) {
		t.Fatal("changed instant accepted")
	}
}

// Called from the existing mandatory real PostgreSQL shadow reservation test,
// using an actual committed, expired hold. Fixture origin is synthetic; the
// DELETE absence and DRA journal are recorded via existing repository APIs.
func checkThermalShadowReleasePreflight(t *testing.T, ctx context.Context, db *sql.DB, r *Repository, b observation.ThermalAllocationBinding, facility string) {
	t.Helper()
	s := b.Scope
	status, err := r.InspectThermalShadowHold(ctx, s, facility)
	if err != nil || !status.Held || !status.EvidenceExpired || status.ReleasePreflightCount != 0 || status.CreateStatus != operation.Pending {
		t.Fatalf("expired hold inspection %+v %v", status, err)
	}
	badScope := s
	badScope.ProjectID = "foreign"
	if got, err := r.InspectThermalShadowHold(ctx, badScope, facility); !errors.Is(err, ErrThermalShadowReleaseUnproven) || got.Held {
		t.Fatalf("foreign hold inspection %+v %v", got, err)
	}
	suffix := randomSuffix(t)
	target := "tenant-a/job-" + suffix
	uid := "job-uid-" + suffix
	execOne := func(query string, args ...any) {
		t.Helper()
		res, e := db.ExecContext(ctx, query, args...)
		if e != nil {
			t.Fatal(e)
		}
		n, e := res.RowsAffected()
		if e != nil || n != 1 {
			t.Fatalf("fixture changed %d %v", n, e)
		}
	}
	// Fixture-only historical CREATE/RELEASING state, not a release writer.
	execOne("UPDATE public.compute_operations SET status='SUCCEEDED',provider_resource_id=$3,provider_resource_uid=$4,version=version+1 WHERE tenant_id=$1 AND compute_operation_id=$2", s.TenantID, b.CreateOperationID, target, uid)
	execOne("UPDATE public.compute_workloads SET desired_generation=2,desired_state='DELETE_REQUESTED',observed_phase='RELEASING',version=version+1 WHERE tenant_id=$1 AND workload_id=$2", s.TenantID, s.WorkloadID)
	execOne("UPDATE public.compute_allocations SET phase='RELEASING',version=version+1 WHERE tenant_id=$1 AND allocation_id=$2", s.TenantID, s.AllocationID)
	create, err := r.GetOperation(ctx, s.TenantID, b.CreateOperationID)
	if err != nil {
		t.Fatal(err)
	}
	d := operation.Operation{ID: "delete-shadow-" + suffix, TenantID: s.TenantID, WorkloadID: s.WorkloadID, ProviderID: s.ProviderID, Generation: 2, Version: 1, Kind: operation.Delete,
		Status: operation.Pending, RequestDigest: "sha256:" + strings.Repeat("d", 64), IdempotencyKey: "delete-key-" + suffix, TargetResourceID: target, TargetResourceUID: uid}
	// Persist the actual structural snapshot and CREATE pin before DELETE
	// intent. Both fixture devices belong to the same historical Claim.
	var asOf time.Time
	if err := db.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&asOf); err != nil {
		t.Fatal(err)
	}
	fence := ReleaseCommitFence{TenantID: s.TenantID, WorkloadID: s.WorkloadID, AllocationID: s.AllocationID, ProviderID: s.ProviderID,
		CreateOperationID: create.ID, DeleteOperationID: d.ID, TargetResourceID: target, TargetResourceUID: uid, AllocationGeneration: 1, DeleteGeneration: 2,
		WorkloadVersion: 2, AllocationVersion: 2, CreateOperationVersion: int64(create.Version), DeleteOperationVersion: int64(d.Version)}
	candidate, signed, verifier, privateKey := signedSameTxFixture(t, fence, asOf)
	snapshot := *candidate.PreDeleteSnapshot
	secondDevice := snapshot.Devices[0]
	secondDevice.Device = "device-b"
	snapshot.Devices = append(snapshot.Devices, secondDevice)
	bindings, err := provider.NewPostgresKueueJobBindingStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := bindings.PutCreatePin(snapshot.Namespace, thermalOperationRequest(create), snapshot.Job.Name, snapshot.Job.UID); err != nil {
		t.Fatal(err)
	}
	pin, err := bindings.PutPreDeleteDRASnapshot(snapshot.Namespace, thermalOperationRequest(d), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	candidate.PreDeleteSnapshot = &pin
	d, _, err = r.CreateOperation(ctx, d, "delete-event-"+suffix, "corr-shadow")
	if err != nil {
		t.Fatal(err)
	}
	d, err = r.ClaimOperation(ctx, d.TenantID, d.ID, d.Version, "worker", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	d, err = r.StartOperation(ctx, d.TenantID, d.ID, d.Version, "worker", d.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	d, err = r.MarkOperationUnknown(ctx, d.TenantID, d.ID, d.Version, "worker", d.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	d, err = r.BeginOperationReconciliation(ctx, d.TenantID, d.ID, d.Version, "", 0, "reconciler", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	obs := trustedObservation(d, operation.TargetAbsent)
	obs.TargetResourceID, obs.TargetResourceUID = target, uid
	evidence := inspectionEvidence(d, obs)
	d, err = r.ReconcileOperation(ctx, d.TenantID, d.ID, d.Version, "reconciler", d.FenceToken, evidence)
	if err != nil || d.Status != operation.Succeeded {
		t.Fatalf("reconcile %+v %v", d, err)
	}
	// Use a durable read instead of reconstructing success/absence from a
	// phase label; the timestamp comes from stored canonical evidence.
	_, durable, err := r.ReadDurableDeleteAbsence(ctx, s.TenantID, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	candidate.Create, candidate.Delete, candidate.ProviderAbsence = create, d, durable.Observation
	second := candidate
	second.PriorPodClaim.Claim.Device = secondDevice
	second.ClaimUnallocated.PreviousDevice = secondDevice
	secondSigned := signed
	secondSigned.Event.EventID += "-second"
	secondSigned.Event.AllocatedDevice = secondDevice
	payload, err := json.Marshal(secondSigned.Event)
	if err != nil {
		t.Fatal(err)
	}
	secondSigned.Signature = ed25519.Sign(privateKey, append([]byte("CCP:DRA:NodeUnprepareResources:v1\n"), payload...))
	firstInput := ThermalShadowDevicePreflight{Verifier: verifier, Candidate: candidate, Signed: signed}
	secondInput := ThermalShadowDevicePreflight{Verifier: verifier, Candidate: second, Signed: secondSigned}
	full := []ThermalShadowDevicePreflight{firstInput, secondInput}
	denyBatch := func(batch []ThermalShadowDevicePreflight, want error) {
		t.Helper()
		if n, err := r.RecordThermalShadowClaimCoverage(ctx, s, facility, batch); n != 0 || !errors.Is(err, want) {
			t.Fatalf("batch denial appended=%d err=%v want=%v", n, err, want)
		}
	}

	deny := func(scope observation.ThermalAllocationScope, c provider.ReleaseEvidenceCandidate, v provider.SignedDRAUnprepare, want error) {
		t.Helper()
		if fresh, err := r.RecordThermalShadowReleasePreflight(ctx, scope, facility, verifier, c, v); fresh || !errors.Is(err, want) {
			t.Fatalf("preflight denial created=%t err=%v want=%v", fresh, err, want)
		}
	}
	deny(s, candidate, signed, provider.ErrDRAReceiptSourceUntrusted)
	if _, err := db.ExecContext(ctx, `INSERT INTO public.dra_unprepare_source_keys
		(cluster_id,source_id,key_id,tenant_id,provider_id,driver,public_key,valid_from,valid_until,maximum_age_seconds,future_skew_seconds)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,600,30)`,
		signed.Event.ClusterID, signed.Event.SourceID, signed.Event.KeyID, s.TenantID, s.ProviderID, signed.Event.Driver,
		privateKey.Public().(ed25519.PublicKey), asOf.Add(-time.Hour), asOf.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	deny(s, candidate, signed, provider.ErrDRAReceiptNotRecorded)
	dsn, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	dsn.User = url.UserPassword("ccp_dra_receipt_ingest", "dra-ingest-ci-only")
	journal, writerDB, err := provider.OpenRestrictedDRAUnprepareReceiptJournal(ctx, dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	defer writerDB.Close()
	if fresh, err := journal.VerifyAndRecord(ctx, verifier, candidate, signed, asOf); err != nil || !fresh {
		t.Fatalf("journal record %t %v", fresh, err)
	}
	bad := candidate
	bad.ProviderAbsence.ResourceVersion = "not-the-durable-absence"
	deny(s, bad, signed, ErrThermalShadowReleaseUnproven)
	bad = candidate
	bad.Create.RequestDigest = "sha256:" + strings.Repeat("e", 64)
	deny(s, bad, signed, ErrThermalShadowReleaseUnproven)
	deny(badScope, candidate, signed, ErrThermalShadowReleaseUnproven)
	badScope = s
	badScope.PoolID = "foreign-pool"
	deny(badScope, candidate, signed, ErrThermalShadowReleaseUnproven)
	tampered := signed
	tampered.Signature = append([]byte(nil), signed.Signature...)
	tampered.Signature[0] ^= 0xff
	deny(s, candidate, tampered, provider.ErrUncorrelatedDRAUnprepare)

	// Same actual record can be rolled back after all checks.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	if fresh, err := recordThermalShadowReleaseTx(ctx, tx, s, facility, verifier, candidate, signed); err != nil || !fresh {
		_ = tx.Rollback()
		t.Fatalf("preflight rollback %t %v", fresh, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got, err := r.InspectThermalShadowHold(ctx, s, facility); err != nil || got.ReleasePreflightCount != 0 || !got.Held {
		t.Fatalf("partial record after rollback %+v %v", got, err)
	}
	denyBatch(full[:1], ErrThermalShadowReleaseUnproven)
	wrongCreatePin := firstInput
	wrongCreatePin.Candidate.Create.RequestDigest = "sha256:" + strings.Repeat("e", 64)
	denyBatch([]ThermalShadowDevicePreflight{wrongCreatePin, secondInput}, ErrThermalShadowReleaseUnproven)
	changedView := secondInput
	changedView.Candidate.ClaimUnallocated.CurrentClaim.ResourceVersion = "different-view"
	denyBatch([]ThermalShadowDevicePreflight{firstInput, changedView}, ErrThermalShadowReleaseUnproven)
	denyBatch([]ThermalShadowDevicePreflight{firstInput, firstInput}, ErrThermalShadowReleaseUnproven)
	crossCluster := secondInput
	crossCluster.Signed.Event.ClusterID = "different-cluster"
	denyBatch([]ThermalShadowDevicePreflight{firstInput, crossCluster}, ErrThermalShadowReleaseUnproven)
	underspecified := firstInput
	badPin := pin
	badPin.Devices = pin.Devices[:1]
	badPin.Digest = "sha256:" + strings.Repeat("a", 64)
	underspecified.Candidate.PreDeleteSnapshot = &badPin
	denyBatch([]ThermalShadowDevicePreflight{underspecified}, ErrThermalShadowReleaseUnproven)
	denyBatch([]ThermalShadowDevicePreflight{underspecified, secondInput}, ErrThermalShadowReleaseUnproven)
	// First event is journaled and valid; second is not. The first append
	// must roll back, including when the caller reversed device order.
	denyBatch([]ThermalShadowDevicePreflight{secondInput, firstInput}, provider.ErrDRAReceiptNotRecorded)
	if got, err := r.InspectThermalShadowHold(ctx, s, facility); err != nil || got.ReleasePreflightCount != 0 || !got.Held {
		t.Fatalf("partial batch persisted %+v %v", got, err)
	}
	if fresh, err := journal.VerifyAndRecord(ctx, verifier, second, secondSigned, asOf); err != nil || !fresh {
		t.Fatalf("second journal record %t %v", fresh, err)
	}
	if n, err := r.RecordThermalShadowClaimCoverage(ctx, s, facility, full); err != nil || n != 2 {
		t.Fatalf("complete claim append %d %v", n, err)
	}
	if n, err := r.RecordThermalShadowClaimCoverage(ctx, s, facility, []ThermalShadowDevicePreflight{secondInput, firstInput}); err != nil || n != 0 {
		t.Fatalf("complete claim replay %d %v", n, err)
	}

	var recorded time.Time
	if err := db.QueryRowContext(ctx, `SELECT recorded_at FROM ccp_thermal_shadow_candidate.release_preflights WHERE allocation_id=$1 AND event_id=$2`, s.AllocationID, signed.Event.EventID).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if fresh, err := r.RecordThermalShadowReleasePreflight(ctx, s, facility, verifier, candidate, signed); err != nil || fresh {
		t.Fatalf("preflight replay %t %v", fresh, err)
	}
	var after time.Time
	if err := db.QueryRowContext(ctx, `SELECT recorded_at FROM ccp_thermal_shadow_candidate.release_preflights WHERE allocation_id=$1 AND event_id=$2`, s.AllocationID, signed.Event.EventID).Scan(&after); err != nil || !after.Equal(recorded) {
		t.Fatalf("replay rewrote time %v %v", after, err)
	}
	for _, q := range []string{
		"UPDATE ccp_thermal_shadow_candidate.reservations SET recorded_at=recorded_at WHERE allocation_id=$1",
		"DELETE FROM ccp_thermal_shadow_candidate.charges WHERE allocation_id=$1",
		"DELETE FROM ccp_thermal_shadow_candidate.release_preflights WHERE allocation_id=$1",
	} {
		_, e := db.ExecContext(ctx, q, s.AllocationID)
		var pgErr *pgconn.PgError
		if !errors.As(e, &pgErr) || pgErr.Code != "55000" {
			t.Fatalf("history rewrite not rejected: %v", e)
		}
	}
	// A version advance does not rewrite the historical record.
	execOne("UPDATE public.compute_workloads SET version=version+1 WHERE tenant_id=$1 AND workload_id=$2", s.TenantID, s.WorkloadID)
	deny(s, candidate, signed, ErrIdempotencyConflict)
	denyBatch(full, ErrIdempotencyConflict)
	if _, err := db.ExecContext(ctx, `INSERT INTO public.dra_unprepare_source_revocations(cluster_id,source_id,key_id,reason) VALUES($1,$2,$3,'shadow-test-revocation')`,
		signed.Event.ClusterID, signed.Event.SourceID, signed.Event.KeyID); err != nil {
		t.Fatal(err)
	}
	deny(s, candidate, signed, provider.ErrDRAReceiptSourceUntrusted)
	denyBatch(full, provider.ErrDRAReceiptSourceUntrusted)
	// New repository instance observes persisted history and retained hold;
	// this is not a claim that a PostgreSQL server restart was exercised.
	reopened, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.InspectThermalShadowHold(ctx, s, facility)
	if err != nil || !got.Held || !got.EvidenceExpired || got.ReleasePreflightCount != 2 || got.CreateStatus != operation.Succeeded || got.AllocationPhase != "RELEASING" || got.WorkloadPhase != "RELEASING" ||
		got.BudgetSHA256 != status.BudgetSHA256 || got.DemandSHA256 != status.DemandSHA256 {
		t.Fatalf("recovery projection changed accounting/authority %+v %v", got, err)
	}
	t.Log("thermal_shadow_claim_coverage=PASS postgres=real expected_devices=2 partial=denied rollback=atomic replay=immutable physical_release=false")
	t.Log("thermal_shadow_release_preflight=PASS postgres=real recorded_absence=exact immutable_history=true revoked_replay=denied hold_retained=true physical_release=false")
}

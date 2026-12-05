package postgres

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

type facilityReleaseFixture struct {
	eventID, deleteID, correlationID, causationID string
	driverEventID, driverDigest, snapshotDigest   string
	receipt                                       provider.DRAUnprepareEvent
}

// Exercise the real accepted DELETE, reconciliation outbox and restricted
// signed receipt append. Only terminal RELEASED/Outbox publication itself is
// a disposable fixture here; the separate HTTP API authority test exercises
// the real release producer with independently registered history sources.
func prepareFacilityReleaseFixture(t *testing.T, ctx context.Context, db *sql.DB, repo *Repository, dsn string, p facilityReserveRequest, create operation.Operation) facilityReleaseFixture {
	t.Helper()
	suffix := randomSuffix(t)
	remove := operation.Operation{
		ID: "delete-facility-" + suffix, TenantID: p.TenantID, WorkloadID: p.WorkloadID,
		ProviderID: p.ProviderID, IdempotencyKey: "delete-facility-" + suffix,
		RequestDigest: "sha256:" + strings.Repeat("d", 64), Generation: 2, Version: 1,
		Kind: operation.Delete, Status: operation.Pending,
		TargetResourceID: create.ProviderResourceID, TargetResourceUID: create.ProviderResourceUID,
	}
	remove, created, err := repo.AcceptWorkloadDelete(ctx, AcceptWorkloadDeleteParams{
		Scope: WorkloadDeleteScope{
			ProjectID: p.ProjectID, OwnerService: p.Service, OwnerResourceType: p.ResourceType, OwnerResourceID: p.ResourceID,
		},
		Operation: remove, CreateOperationID: create.ID, WorkloadEventID: "workload-delete-" + suffix,
		OperationEventID: "operation-delete-" + suffix, CorrelationID: "corr-delete-" + suffix,
	})
	if !created || err != nil {
		t.Fatalf("accepted DELETE: %t %v", created, err)
	}
	remove = reconcileDeleteFixture(t, repo, ctx, remove, operation.TargetAbsent)
	_, absence, err := repo.ReadDurableDeleteAbsence(ctx, p.TenantID, remove.ID)
	if err != nil {
		t.Fatal(err)
	}
	fence := ReleaseCommitFence{
		TenantID: p.TenantID, WorkloadID: p.WorkloadID, AllocationID: p.AllocationID,
		ProviderID: p.ProviderID, CreateOperationID: create.ID, DeleteOperationID: remove.ID,
		TargetResourceID: create.ProviderResourceID, TargetResourceUID: create.ProviderResourceUID,
		AllocationGeneration: 1, DeleteGeneration: 2, WorkloadVersion: 2, AllocationVersion: 2,
		CreateOperationVersion: int64(create.Version), DeleteOperationVersion: int64(remove.Version),
	}
	var asOf time.Time
	if err := db.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&asOf); err != nil {
		t.Fatal(err)
	}
	candidate, signed, verifier, privateKey := signedSameTxFixture(t, fence, asOf)
	candidate.Create, candidate.Delete, candidate.ProviderAbsence = create, remove, absence.Observation
	event := signed.Event
	if _, err := db.ExecContext(ctx, `INSERT INTO public.dra_unprepare_source_keys
		(cluster_id,source_id,key_id,tenant_id,provider_id,driver,public_key,valid_from,valid_until,maximum_age_seconds,future_skew_seconds)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,600,30)`, event.ClusterID, event.SourceID, event.KeyID, p.TenantID, p.ProviderID,
		event.Driver, privateKey.Public().(ed25519.PublicKey), asOf.Add(-time.Hour), asOf.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("ccp_dra_receipt_ingest", "dra-ingest-ci-only")
	journal, writerDB, err := provider.OpenRestrictedDRAUnprepareReceiptJournal(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer writerDB.Close()
	if fresh, err := journal.VerifyAndRecord(ctx, verifier, candidate, signed, asOf); !fresh || err != nil {
		t.Fatalf("restricted receipt record: %t %v", fresh, err)
	}
	verified, err := verifier.Correlate(candidate, signed, asOf)
	if err != nil {
		t.Fatal(err)
	}
	id, err := DRAReleaseCommitEventID(p.TenantID, p.AllocationID, remove.ID)
	if err != nil {
		t.Fatal(err)
	}
	return facilityReleaseFixture{
		eventID: id, deleteID: remove.ID, correlationID: absence.CorrelationID, causationID: absence.EventID,
		driverEventID: event.EventID, driverDigest: verified.PayloadSHA256, snapshotDigest: verified.PreDeleteSnapshotDigest,
		receipt: event,
	}
}

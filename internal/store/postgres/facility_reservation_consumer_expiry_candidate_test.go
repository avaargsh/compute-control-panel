package postgres

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/observation"
)

// Prove expiry after the consumer returned true, not merely rejection before
// the first INSERT. Leave constraints deferred and ask PostgreSQL to commit
// after its own clock crosses the immutable permit deadline.
func checkFacilityConsumerExpiryCandidate(t *testing.T, ctx context.Context, writer, verifier *sql.DB, request facilityReserveRequest, verified observation.VerifiedFacilityAssessment, mapping *facility.CanonicalMapping, evidence facilityPermitEvidenceCandidate, args []any) {
	t.Helper()
	for _, invalid := range []time.Duration{0, -time.Second, time.Minute + time.Second} {
		if permit, err := issueFacilityReservationPermitWithLifetimeCandidate(ctx, verifier, request, mapping, evidence, invalid); permit.id != "" || err != errFacilityFence {
			t.Fatalf("invalid verifier lifetime %v: %+v %v", invalid, permit, err)
		}
	}
	permit, err := issueFacilityReservationPermitWithLifetimeCandidate(ctx, verifier, request, mapping, evidence, 5*time.Second)
	if err != nil || !validSHA256Digest(permit.id) {
		t.Fatalf("short-lived signed permit: %+v %v", permit, err)
	}
	// The independent verifier may only choose a shorter window. It cannot
	// extend the one-minute maximum or an evidence-specific deadline.
	tx, err := writer.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	const consume = "SELECT public.compute_facility_consume_reservation_permit($1,$2,$3,$4,$5)"
	var created bool
	if err := tx.QueryRowContext(ctx, consume, permit.id, args[1], args[2], args[3], args[4]).Scan(&created); err != nil || !created {
		t.Fatalf("short-lived permit not consumed before expiry: %t %v", created, err)
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_sleep(GREATEST(0,EXTRACT(EPOCH FROM
		($1::timestamptz-clock_timestamp())))::double precision+0.050)`, permit.validUntil); err != nil {
		t.Fatal(err)
	}
	var expired bool
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()>=$1::timestamptz", permit.validUntil).Scan(&expired); err != nil || !expired {
		t.Fatalf("database-clock expiry not established: %t %v", expired, err)
	}
	if err := tx.Commit(); !facilityCutoverError(err, "55000", "facility permit or receipt expired at commit fence") {
		t.Fatalf("expired permit committed after successful function call: %v", err)
	}
	if created, err := consumeFacilityReservationPermitCandidate(ctx, writer, request, verified, mapping, permit.id); created || !facilityCutoverError(err, "55000", "facility permit expired or not yet valid") {
		t.Fatalf("expired permit retry: %t %v", created, err)
	}
	// The caller subsequently checks zero claims and zero receipts.
	t.Log("facility_reservation_consumer_expiry=PASS postgres=real verifier=restricted writer=restricted short_lifetime=bounded function_return=true deferred_commit=denied expired_retry=denied production=false")
}

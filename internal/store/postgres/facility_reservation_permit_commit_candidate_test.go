package postgres

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
)

// Apply the commit-fence DDL transactionally for each case, then roll it
// back (including the positive fixture). The original standalone claim
// rehearsal runs separately afterwards, unchanged. This exercises structural
// coupling and budget arithmetic, NOT a real independent signature verifier.
func checkFacilityReservationPermitCommitFence(t *testing.T, ctx context.Context, admin *sql.DB, claim string, args []any, winner, loser facilityReserveRequest) {
	t.Helper()
	ddl, err := os.ReadFile("../../../migrations/candidates/facility_reservation_permit_commit.sql")
	if err != nil {
		t.Fatal(err)
	}
	demands, err := canonicalFacilityDemands(loser)
	if err != nil {
		t.Fatal(err)
	}
	// The donor provides a structurally valid candidate receipt only. The
	// actual allocation, demand digest and domain evidence come from the
	// separate permit / target domain. Never expose this as a writer API.
	const insert = `INSERT INTO public.compute_facility_capacity_reservations
		(allocation_id,workload_id,tenant_id,provider_id,desired_generation,create_operation_id,
		 domain_id,kind,domain_revision,watts,evidence_digest,evidence_valid_until,
		 qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until,qualification_watts,
		 topology_revision,topology_evidence_digest,topology_valid_until,topology_manifest_digest,
		 telemetry_mode,telemetry_source_id,telemetry_key_digest,signed_request_digest,signed_approval_receipt,reserved_at)
		SELECT $1,$2,$3,$4,$5,$6,d.domain_id,d.kind,d.revision,$9,d.evidence_digest,d.valid_until,
		 'REAL',d.qualification_revision,d.qualification_evidence_digest,d.qualification_valid_until,d.qualified_watts,
		 donor.topology_revision,donor.topology_evidence_digest,donor.topology_valid_until,donor.topology_manifest_digest,
		 donor.telemetry_mode,donor.telemetry_source_id,donor.telemetry_key_digest,$10,donor.signed_approval_receipt,clock_timestamp()
		FROM public.compute_facility_capacity_domains d CROSS JOIN LATERAL (
		 SELECT r.* FROM public.compute_facility_capacity_reservations r WHERE r.allocation_id=$11 AND r.kind=d.kind
		 ORDER BY r.domain_id LIMIT 1
		) donor WHERE d.domain_id=$7 AND d.kind=$8`
	add := func(tx *sql.Tx, d facilityDemand, digest any) error {
		_, err := tx.ExecContext(ctx, insert, loser.AllocationID, loser.WorkloadID, loser.TenantID, loser.ProviderID,
			loser.Generation, args[7], d.Domain.ID, d.Domain.Kind, d.Watts, digest, winner.AllocationID)
		return err
	}
	state := func(err error, code, message string) bool {
		var pg interface{ SQLState() string }
		return errors.As(err, &pg) && pg.SQLState() == code && strings.Contains(err.Error(), message)
	}
	assertAbsent := func() {
		t.Helper()
		var claims, holds int
		if err := admin.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM public.compute_facility_reservation_permit_claims WHERE allocation_id=$1),
			(SELECT count(*) FROM public.compute_facility_capacity_reservations WHERE allocation_id=$1)`, loser.AllocationID).Scan(&claims, &holds); err != nil || claims != 0 || holds != 0 {
			t.Fatalf("permit transaction leaked claims=%d holds=%d err=%v", claims, holds, err)
		}
	}
	for _, tc := range []struct {
		name       string
		claim      bool
		rows       int
		tamper     bool
		digest     bool
		fits       bool
		message    string
		driftQuery string
		driftArg   any
	}{
		{name: "orphan", claim: true, message: "exact complete reservation set"},
		{name: "raw", rows: 1, message: "same-transaction permit claim"},
		{name: "partial", claim: true, rows: 1, message: "exact complete reservation set"},
		{name: "changed watts", claim: true, rows: len(demands), tamper: true, message: "exact complete reservation set"},
		{name: "changed digest", claim: true, rows: len(demands), digest: true, message: "exact complete reservation set"},
		{name: "over capacity", claim: true, rows: len(demands), message: "exceeds current domain capacity"},
		{name: "post claim workload version", claim: true, rows: len(demands), fits: true,
			driftQuery: "UPDATE public.compute_workloads SET version=version+1 WHERE workload_id=$1",
			driftArg:   loser.WorkloadID, message: "facility permit workload not current"},
		{name: "post claim allocation version", claim: true, rows: len(demands), fits: true,
			driftQuery: "UPDATE public.compute_allocations SET version=version+1 WHERE allocation_id=$1",
			driftArg:   loser.AllocationID, message: "facility permit allocation not current"},
		{name: "post claim workload request", claim: true, rows: len(demands), fits: true,
			driftQuery: "UPDATE public.compute_workloads SET request_digest='sha256:' || repeat('f',64) WHERE workload_id=$1",
			driftArg:   loser.WorkloadID, message: "facility permit workload not current"},
		{name: "post claim CREATE request", claim: true, rows: len(demands), fits: true,
			driftQuery: "UPDATE public.compute_operations SET provider_request_digest='sha256:' || repeat('f',64) WHERE compute_operation_id=$1",
			driftArg:   args[7], message: "facility permit CREATE not current"},
		{name: "post claim project scope", claim: true, rows: len(demands), fits: true,
			driftQuery: "UPDATE public.compute_workloads SET project_id=project_id || '-substituted' WHERE workload_id=$1",
			driftArg:   loser.WorkloadID, message: "facility permit workload not current"},
		{name: "post claim pool scope", claim: true, rows: len(demands), fits: true,
			driftQuery: "UPDATE public.compute_allocations SET pool_id=pool_id || '-substituted' WHERE allocation_id=$1",
			driftArg:   loser.AllocationID, message: "facility permit allocation not current"},
		{name: "post claim accepted event", claim: true, rows: len(demands), fits: true,
			driftQuery: `UPDATE public.compute_outbox_events
				SET payload=jsonb_set(payload,'{operation_id}','"substituted"'::jsonb)
				WHERE producer='compute-control-panel' AND aggregate_type='compute_workload'
				AND aggregate_id=$1 AND aggregate_version=1 AND event_type='compute.workload.accepted.v1'`,
			driftArg: loser.WorkloadID, message: "facility permit accepted event not current"},
		{name: "complete fixture", claim: true, rows: len(demands), fits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := admin.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, string(ddl)); err != nil {
				t.Fatalf("%s DDL: %v", tc.name, err)
			}
			if tc.fits {
				// Only a rollback-only administrative fixture increases
				// headroom; the existing 12 kW capacity is never changed
				// durably, and the 16 kW negative control must fail.
				for _, d := range demands {
					if _, err := tx.ExecContext(ctx, `UPDATE public.compute_facility_capacity_domains
						SET rated_watts=20000,qualified_watts=20000,operational_watts=20000
						WHERE domain_id=$1 AND kind=$2`, d.Domain.ID, d.Domain.Kind); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.claim {
				if _, err := tx.ExecContext(ctx, claim, args...); err != nil {
					t.Fatalf("%s claim: %v", tc.name, err)
				}
			}
			for i, d := range demands[:tc.rows] {
				if tc.tamper && i == 0 {
					d.Watts--
				}
				digest := args[8]
				if tc.digest && i == 0 {
					digest = testDigest([]byte("substituted-signed-request"))
				}
				err := add(tx, d, digest)
				if !tc.claim {
					if !state(err, "55000", tc.message) {
						t.Fatalf("%s insert: %v", tc.name, err)
					}
					return
				}
				if err != nil {
					t.Fatalf("%s insert: %v", tc.name, err)
				}
			}
			if tc.driftQuery != "" {
				// The approved binding can drift inside the same transaction
				// despite row locks. Exercise the deferred fence after this
				// mutation, with sufficient capacity and a complete receipt.
				result, err := tx.ExecContext(ctx, tc.driftQuery, tc.driftArg)
				if err != nil {
					t.Fatal(err)
				}
				if count, err := result.RowsAffected(); err != nil || count != 1 {
					t.Fatalf("authority change rows=%d err=%v", count, err)
				}
				if _, err := tx.ExecContext(ctx, "SAVEPOINT probe_fence"); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.ExecContext(ctx, "SET CONSTRAINTS ALL IMMEDIATE"); !state(err, "55000", tc.message) {
					// On the vulnerable baseline, never commit the
					// deliberately invalid fixture or its candidate DDL.
					t.Errorf("post-claim authority drift accepted: %v", err)
					return
				}
				if _, err := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT probe_fence"); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(); !state(err, "55000", tc.message) {
					t.Fatalf("deferred commit accepted authority drift: %v", err)
				}
				return
			}
			if !tc.fits {
				// Commit itself must fail, including every inserted row.
				if err := tx.Commit(); !state(err, "55000", tc.message) {
					t.Fatalf("%s commit: %v", tc.name, err)
				}
				return
			}
			if _, err := tx.ExecContext(ctx, "SET CONSTRAINTS ALL IMMEDIATE"); err != nil {
				t.Fatalf("exact complete fixture rejected: %v", err)
			}
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_capacity_reservations
				WHERE allocation_id=$1`, loser.AllocationID).Scan(&count); err != nil || count != len(demands) {
				t.Fatalf("complete fixture rows=%d err=%v", count, err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE public.compute_facility_capacity_reservations
				SET watts=watts-1 WHERE allocation_id=$1`, loser.AllocationID); !state(err, "23514", "receipt is immutable") {
				t.Fatalf("receipt changed after immediate validation: %v", err)
			}
		})
		assertAbsent()
		var cap int64
		if err := admin.QueryRowContext(ctx, `SELECT operational_watts FROM public.compute_facility_capacity_domains
			WHERE domain_id=$1 AND kind=$2`, demands[0].Domain.ID, demands[0].Domain.Kind).Scan(&cap); err != nil || cap != 12000 {
			t.Fatalf("fixture capacity leaked: watts=%d err=%v", cap, err)
		}
	}
	if !t.Failed() {
		t.Log("facility_reservation_permit_commit_authority=PASS postgres=real post_claim_drift=7 immediate_fence=denied deferred_commit=denied rollback=verified production=false")
		t.Log("facility_reservation_permit_commit_fence=PASS postgres=real orphan=denied raw=denied partial=denied watts_tampering=denied digest_tampering=denied oversubscribed=denied complete_fixture=validated mutation=denied rollback=verified runtime_admission=false production=false")
	}
}

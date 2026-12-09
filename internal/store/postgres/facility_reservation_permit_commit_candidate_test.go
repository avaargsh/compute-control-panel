package postgres

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/pgtest"
)

// Disposable donor receipt, never a writer API.
const facilityPermitDonorRowsSQL = `INSERT INTO public.compute_facility_capacity_reservations
		(allocation_id,workload_id,tenant_id,provider_id,desired_generation,create_operation_id,
		 domain_id,kind,domain_revision,watts,evidence_digest,evidence_valid_until,
		 qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until,qualification_watts,
		 topology_revision,topology_evidence_digest,topology_valid_until,topology_manifest_digest,
		 telemetry_mode,telemetry_source_id,telemetry_key_digest,signed_request_digest,signed_approval_receipt,reserved_at)
		SELECT $1,$2,$3,$4,$5,$6,d.domain_id,d.kind,d.revision,$9,d.evidence_digest,d.valid_until,
		 'REAL',d.qualification_revision,d.qualification_evidence_digest,d.qualification_valid_until,d.qualified_watts,
		 donor.topology_revision,donor.topology_evidence_digest,donor.topology_valid_until,donor.topology_manifest_digest,
		 donor.telemetry_mode,donor.telemetry_source_id,donor.telemetry_key_digest,$10,
			 jsonb_set(donor.signed_approval_receipt,'{signers}',CASE WHEN $13::boolean THEN
			 jsonb_set($12::jsonb,'{0,signature_sha256}',to_jsonb('sha256:' || repeat('f',64))) ELSE $12::jsonb END),clock_timestamp()
		FROM public.compute_facility_capacity_domains d CROSS JOIN LATERAL (
		 SELECT r.* FROM public.compute_facility_capacity_reservations r WHERE r.allocation_id=$11 AND r.kind=d.kind
		 ORDER BY r.domain_id LIMIT 1
		) donor WHERE d.domain_id=$7 AND d.kind=$8`

// Install the commit fence once, while the claim table is still empty. Each
// adversarial case then runs in its own rollback-only transaction. The later
// claim rehearsal must also roll back claim-only transactions: a durable claim
// is valid only when its complete reservation set is committed in the same tx.
func checkFacilityReservationPermitCommitFence(t *testing.T, ctx context.Context, admin, verifier *sql.DB, claim string, issued []any, signers string, winner, loser facilityReserveRequest) {
	t.Helper()
	args := issued[:11]
	ddl, err := os.ReadFile("../../../migrations/candidates/facility_reservation_permit_commit.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := pgtest.ExecCatalog(ctx, admin, string(ddl)); err != nil {
		t.Fatalf("apply commit fence: %v", err)
	}
	demands, err := canonicalFacilityDemands(loser)
	if err != nil {
		t.Fatal(err)
	}
	// The donor provides a structurally valid candidate receipt only. The
	// actual allocation, demand digest and domain evidence come from the
	// separate permit / target domain. Never expose this as a writer API.
	add := func(tx *sql.Tx, d facilityDemand, digest any, tamperSigner bool) error {
		_, err := tx.ExecContext(ctx, facilityPermitDonorRowsSQL, loser.AllocationID, loser.WorkloadID, loser.TenantID, loser.ProviderID,
			loser.Generation, args[7], d.Domain.ID, d.Domain.Kind, d.Watts, digest, winner.AllocationID, signers, tamperSigner)
		return err
	}
	checkFacilityReservationPermitConsumerRoleCandidate(t, ctx, admin, verifier, claim, issued, demands, add)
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
	cases := []struct {
		name       string
		claim      bool
		rows       int
		tamper     bool
		digest     bool
		signer     bool
		fits       bool
		message    string
		driftQuery string
		driftArg   any
		earlyFence bool
	}{
		{name: "orphan", claim: true, message: "exact complete reservation set"},
		{name: "raw", rows: 1, message: "same-transaction permit claim"},
		{name: "partial", claim: true, rows: 1, message: "exact complete reservation set"},
		{name: "changed watts", claim: true, rows: len(demands), tamper: true, message: "exact complete reservation set"},
		{name: "changed digest", claim: true, rows: len(demands), digest: true, message: "exact complete reservation set"},
		{name: "changed signer", claim: true, rows: len(demands), signer: true, message: "exact complete reservation set"},
		{name: "over capacity", claim: true, rows: len(demands), message: "exceeds current domain capacity"},
		{name: "post claim workload version", claim: true, rows: len(demands), fits: true,
			driftQuery: "UPDATE public.compute_workloads SET version=version+1 WHERE workload_id=$1",
			driftArg:   loser.WorkloadID},
		{name: "post claim allocation version", claim: true, rows: len(demands), fits: true,
			driftQuery: "UPDATE public.compute_allocations SET version=version+1 WHERE allocation_id=$1",
			driftArg:   loser.AllocationID},
		{name: "post claim workload request", claim: true, rows: len(demands), fits: true,
			driftQuery: "UPDATE public.compute_workloads SET request_digest='sha256:' || repeat('f',64) WHERE workload_id=$1",
			driftArg:   loser.WorkloadID},
		{name: "post claim CREATE request", claim: true, rows: len(demands), fits: true,
			driftQuery: "UPDATE public.compute_operations SET provider_request_digest='sha256:' || repeat('f',64) WHERE compute_operation_id=$1",
			driftArg:   args[7]},
		{name: "post claim project scope", claim: true, rows: len(demands), fits: true,
			driftQuery: "UPDATE public.compute_workloads SET project_id=project_id || '-substituted' WHERE workload_id=$1",
			driftArg:   loser.WorkloadID},
		{name: "post claim pool scope", claim: true, rows: len(demands), fits: true,
			driftQuery: "UPDATE public.compute_allocations SET pool_id=pool_id || '-substituted' WHERE allocation_id=$1",
			driftArg:   loser.AllocationID},
		{name: "post claim accepted event", claim: true, rows: len(demands), fits: true,
			driftQuery: `UPDATE public.compute_outbox_events
				SET payload=jsonb_set(payload,'{operation_id}','"substituted"'::jsonb)
				WHERE producer='compute-control-panel' AND aggregate_type='compute_workload'
				AND aggregate_id=$1 AND aggregate_version=1 AND event_type='compute.workload.accepted.v1'`,
			driftArg: loser.WorkloadID},
		{name: "post claim approval", claim: true, rows: len(demands), fits: true,
			driftQuery: "UPDATE public.compute_facility_mapping_approvals SET revoked_at=clock_timestamp() WHERE facility_id=$1",
			driftArg:   args[1]},
		{name: "post claim signer revocation", claim: true, rows: len(demands), fits: true,
			driftQuery: "UPDATE public.compute_facility_signer_keys SET revoked_at=clock_timestamp() WHERE facility_id=$1 AND role='power-budget'",
			driftArg:   args[1]},
		{name: "post claim domain budget", claim: true, rows: len(demands), fits: true,
			driftQuery: "UPDATE public.compute_facility_capacity_domains SET operational_watts=operational_watts-1 WHERE domain_id=$1",
			driftArg:   demands[0].Domain.ID},
		{name: "post claim existing hold", claim: true, rows: len(demands), fits: true,
			driftQuery: "UPDATE public.compute_facility_capacity_reservations SET watts=watts+1 WHERE allocation_id=$1",
			driftArg:   winner.AllocationID},
		{name: "complete fixture", claim: true, rows: len(demands), fits: true},
	}
	// Exercise the exact same mutations before and after forcing the deferred
	// fence early. Include the original seven identity drifts and four
	// accounting/approval/signer mutations that would invalidate an early check.
	for _, tc := range cases {
		if tc.driftQuery != "" {
			tc.name += " after immediate fence"
			tc.earlyFence = true
			cases = append(cases, tc)
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := admin.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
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
				err := add(tx, d, digest, tc.signer && i == 0)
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
				if tc.earlyFence {
					if _, err := tx.ExecContext(ctx, "SET CONSTRAINTS ALL IMMEDIATE"); err != nil {
						t.Fatalf("complete fixture failed before early mutation probe: %v", err)
					}
				}
				_, err := tx.ExecContext(ctx, tc.driftQuery, tc.driftArg)
				if !state(err, "55000", "facility permit transaction is sealed") {
					// Never persist deliberately invalid baseline fixtures.
					t.Fatalf("authority mutation not sealed: %v", err)
				}
				if err := tx.Commit(); err == nil {
					t.Fatal("transaction committed after rejected authority mutation")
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
				SET watts=watts-1 WHERE allocation_id=$1`, loser.AllocationID); !state(err, "55000", "facility permit transaction is sealed") {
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
	// A normal authority writer must not need access to the private claim
	// table or the trigger function. Verify this with a rollback-only role
	// that has just enough rights for an ordinary no-claim UPDATE.
	t.Run("private guard normal authority writer", func(t *testing.T) {
		tx, err := admin.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `CREATE ROLE ccp_facility_guard_probe NOLOGIN;
			GRANT USAGE ON SCHEMA public TO ccp_facility_guard_probe;
			GRANT SELECT (workload_id,version), UPDATE (version) ON public.compute_workloads TO ccp_facility_guard_probe;
			SET LOCAL ROLE ccp_facility_guard_probe`); err != nil {
			t.Fatal(err)
		}
		var canRead, canExecute bool
		if err := tx.QueryRowContext(ctx, `SELECT
			has_table_privilege(current_user,'public.compute_facility_reservation_permit_claims','SELECT'),
			has_function_privilege(current_user,'public.compute_facility_permit_txn_guard()','EXECUTE')`).Scan(&canRead, &canExecute); err != nil || canRead || canExecute {
			t.Fatalf("private guard privileges changed: read=%v execute=%v err=%v", canRead, canExecute, err)
		}
		result, err := tx.ExecContext(ctx, "UPDATE public.compute_workloads SET version=version+1 WHERE workload_id=$1", loser.WorkloadID)
		if err != nil {
			t.Fatalf("ordinary authority write without claim rejected: %v", err)
		}
		if count, err := result.RowsAffected(); err != nil || count != 1 {
			t.Fatalf("ordinary authority write affected rows=%d err=%v", count, err)
		}
	})

	if !t.Failed() {
		t.Log("facility_reservation_permit_txn_guard_privilege=PASS postgres=real private_claims=denied direct_execute=denied no_claim_update=allowed production=false")
		t.Log("facility_reservation_permit_commit_authority=PASS postgres=real post_claim_drift=11 before_fence=denied after_early_fence=denied commit=denied rollback=verified production=false")
		t.Log("facility_reservation_permit_commit_fence=PASS postgres=real orphan=denied raw=denied partial=denied watts_tampering=denied digest_tampering=denied signer_tampering=denied oversubscribed=denied complete_fixture=validated mutation=denied rollback=verified runtime_admission=false production=false")
	}
}

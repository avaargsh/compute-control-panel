package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/pgtest"
)

func testFacilityTrustedWriter(t *testing.T, ctx context.Context, admin *sql.DB) *Repository {
	t.Helper()
	ddl, err := os.ReadFile("../../../migrations/candidates/facility_trusted_writer.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := pgtest.ExecCatalog(ctx, admin, string(ddl)); err != nil {
		t.Fatal(err)
	}
	db := testFacilityRestrictedLogin(t, ctx, admin, "ccp_facility_writer_candidate", "facility_writer_")
	for _, query := range []string{
		"UPDATE public.compute_workloads SET workload_id=workload_id WHERE false",
		"UPDATE public.compute_allocations SET allocation_id=allocation_id WHERE false",
		"UPDATE public.compute_operations SET compute_operation_id=compute_operation_id WHERE false",
		"UPDATE public.compute_facility_placement_envelopes SET allocation_id=allocation_id WHERE false",
		"UPDATE public.compute_facility_capacity_domains SET domain_id=domain_id WHERE false",
		"UPDATE public.compute_facility_mapping_approvals SET facility_id=facility_id WHERE false",
		"UPDATE public.compute_facility_signer_keys SET facility_id=facility_id WHERE false",
		"UPDATE public.compute_facility_telemetry_sources SET domain_id=domain_id WHERE false",
		"UPDATE public.compute_facility_telemetry_samples SET domain_id=domain_id WHERE false",
		"UPDATE public.compute_facility_telemetry_samples SET signature=signature WHERE false",
		"DELETE FROM public.compute_facility_telemetry_samples WHERE false",
		"UPDATE public.compute_facility_capacity_domains SET operational_watts=operational_watts+1",
		"UPDATE public.compute_facility_mapping_approvals SET revoked_at=clock_timestamp()",
		"UPDATE public.compute_facility_signer_keys SET revoked_at=clock_timestamp()",
		"UPDATE public.compute_facility_capacity_reservations SET watts=watts+1",
		"DELETE FROM public.compute_facility_capacity_reservations",
		"TRUNCATE public.compute_facility_capacity_reservations",
		"INSERT INTO public.compute_facility_capacity_reservations (state) VALUES ('COMMITTED')",
		"INSERT INTO ccp_thermal_shadow_candidate.reservations SELECT * FROM ccp_thermal_shadow_candidate.reservations WHERE false",
		"ALTER TABLE public.compute_facility_capacity_domains DISABLE TRIGGER facility_writer_lock_only",
		"SET session_replication_role='replica'",
		"SET ROLE postgres",
	} {
		_, err := db.ExecContext(ctx, query)
		var state interface{ SQLState() string }
		if !errors.As(err, &state) || state.SQLState() != "42501" {
			t.Fatalf("writer mutation not denied: %q: %v", query, err)
		}
	}
	r, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// testFacilityRestrictedLogin grants a candidate group to a separate disposable
// LOGIN, rather than simulating identity via SET ROLE on the administrator.
func testFacilityRestrictedLogin(t *testing.T, ctx context.Context, admin *sql.DB, group, prefix string) *sql.DB {
	t.Helper()
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := pgtest.CleanupRole(cleanup, admin, group); err != nil {
			t.Errorf("drop candidate group: %v", err)
		}
	})
	login := prefix + randomSuffix(t)
	password := "ci-" + randomSuffix(t)
	if err := pgtest.ExecCatalog(ctx, admin, fmt.Sprintf(`CREATE ROLE %s
		LOGIN PASSWORD '%s' INHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS`, login, password)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := pgtest.CleanupRole(cleanup, admin, login); err != nil {
			t.Errorf("drop candidate login: %v", err)
		}
	})
	if err := pgtest.ExecCatalog(ctx, admin, "GRANT "+group+" TO "+login); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ccp_facility_cross_ledger_ci" {
		t.Fatal("expected disposable loopback database")
	}
	u.User = url.UserPassword(login, password)
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	t.Cleanup(func() { _ = db.Close() })
	var session, effective string
	var super bool
	if err := db.QueryRowContext(ctx, `SELECT session_user,current_user,
		(SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname=current_user)`).Scan(&session, &effective, &super); err != nil ||
		session != login || effective != login || super {
		t.Fatalf("candidate login=%s effective=%s super=%t err=%v", session, effective, super, err)
	}
	return db
}

// Before lockdown, the rollback-only control proves that a restricted writer
// can bypass Go verification with structurally valid, fabricated provenance.
// After lockdown, the same SQL must fail at the database privilege boundary.
func checkFacilityWriterRawInsertNegativeControl(t *testing.T, ctx context.Context, admin, writer *sql.DB, facilityID string, winner, loser facilityReserveRequest, loserCreate string, denied bool) {
	t.Helper()
	if winner.TenantID == loser.TenantID || winner.AllocationID == loser.AllocationID {
		t.Fatal("negative control requires a different allocation and tenant")
	}
	tx, err := writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	var restricted bool
	if err := tx.QueryRowContext(ctx, `SELECT session_user=current_user
		AND session_user<>'ccp_facility_writer_candidate'
		AND pg_has_role(current_user,'ccp_facility_writer_candidate','USAGE')
		AND NOT (SELECT rolsuper OR rolcreaterole OR rolbypassrls FROM pg_catalog.pg_roles WHERE rolname=current_user)`).Scan(&restricted); err != nil || !restricted {
		t.Fatalf("negative control restricted login=%t err=%v", restricted, err)
	}

	// Copy real evidence shape but fabricate the request and approval authority.
	// Both foreign key bindings are valid for the losing tenant. The SQL
	// deliberately omits Go signature, placement and capacity verification.
	result, err := tx.ExecContext(ctx, `INSERT INTO public.compute_facility_capacity_reservations
		(allocation_id,workload_id,tenant_id,provider_id,desired_generation,create_operation_id,
		 domain_id,kind,domain_revision,watts,evidence_digest,evidence_valid_until,
		 qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until,qualification_watts,
		 topology_revision,topology_evidence_digest,topology_valid_until,topology_manifest_digest,
		 telemetry_mode,telemetry_source_id,telemetry_key_digest,signed_request_digest,signed_approval_receipt,reserved_at)
		SELECT $1,$2,$3,$4,$5,$6,domain_id,kind,domain_revision,watts,evidence_digest,evidence_valid_until,
		 qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until,qualification_watts,
		 topology_revision,topology_evidence_digest,topology_valid_until,topology_manifest_digest,
		 telemetry_mode,telemetry_source_id,telemetry_key_digest,$10,
		 jsonb_set(signed_approval_receipt,'{authority_id}','"forged-authority"'::jsonb),clock_timestamp()
		FROM public.compute_facility_capacity_reservations
		WHERE allocation_id=$7 AND domain_id IN ($8,$9)`,
		loser.AllocationID, loser.WorkloadID, loser.TenantID, loser.ProviderID, loser.Generation, loserCreate,
		winner.AllocationID, facilityID+"-feed", facilityID+"-cdu", testDigest([]byte("unverified-negative-control-"+loser.AllocationID)))
	if denied {
		var state interface{ SQLState() string }
		if !errors.As(err, &state) || state.SQLState() != "42501" {
			t.Fatalf("raw writer lockdown did not reject direct insert: %v", err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
	} else {
		if err != nil {
			t.Fatalf("raw writer negative control insert: %v", err)
		}
		if n, err := result.RowsAffected(); err != nil || n != 2 {
			t.Fatalf("forged rows=%d want=2 err=%v", n, err)
		}
		for _, domain := range []string{facilityID + "-feed", facilityID + "-cdu"} {
			var held, limit int64
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(sum(a.watts),0)::bigint,d.operational_watts
				FROM public.compute_facility_capacity_domains d JOIN public.compute_facility_capacity_accounting a
				ON a.domain_id=d.domain_id AND a.kind=d.kind
				WHERE d.domain_id=$1 AND a.accounting_state<>'RELEASED' GROUP BY d.operational_watts`, domain).Scan(&held, &limit); err != nil || held != 16000 || limit != 12000 {
				t.Fatalf("raw insert negative control domain=%s held=%d limit=%d err=%v", domain, held, limit, err)
			}
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
	}
	var rows int
	if err := admin.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_capacity_reservations
		WHERE allocation_id=$1`, loser.AllocationID).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("negative control rollback rows=%d err=%v", rows, err)
	}
	for _, domain := range []string{facilityID + "-feed", facilityID + "-cdu"} {
		var held int64
		if err := admin.QueryRowContext(ctx, `SELECT COALESCE(sum(watts),0)::bigint
			FROM public.compute_facility_capacity_accounting WHERE domain_id=$1 AND accounting_state<>'RELEASED'`, domain).Scan(&held); err != nil || held != 8000 {
			t.Fatalf("negative control rollback domain=%s held=%d err=%v", domain, held, err)
		}
	}
	if denied {
		t.Log("facility_writer_raw_insert_fence=PASS postgres=real login=restricted forged_insert=denied power_held=8000 cooling_held=8000 production=false")
		return
	}
	t.Log("facility_writer_raw_insert_negative_control=REPRODUCED postgres=real login=restricted forged_rows=2 power_held=16000 cooling_held=16000 limit=12000 rollback=verified safe=false production=false")
}

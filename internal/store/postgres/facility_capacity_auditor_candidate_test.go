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

func checkFacilityCapacityAuditorCandidate(t *testing.T, ctx context.Context, admin *sql.DB, facilityID string) {
	t.Helper()
	ddl, err := os.ReadFile("../../../migrations/candidates/facility_capacity_auditor.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := pgtest.ExecCatalog(ctx, admin, string(ddl)); err != nil {
		t.Fatal(err)
	}
	const auditor = "ccp_facility_capacity_auditor_candidate"
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := pgtest.CleanupRole(cleanup, admin, auditor); err != nil {
			t.Errorf("drop auditor role: %v", err)
		}
	})
	login := "facility_auditor_" + randomSuffix(t)
	password := "ci-" + randomSuffix(t)
	if err := pgtest.ExecCatalog(ctx, admin, fmt.Sprintf(`CREATE ROLE %s
		LOGIN PASSWORD '%s' NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS`, login, password)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := pgtest.CleanupRole(cleanup, admin, login); err != nil {
			t.Errorf("drop auditor login: %v", err)
		}
	})
	if err := pgtest.ExecCatalog(ctx, admin, "GRANT "+auditor+" TO "+login); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ccp_facility_cross_ledger_ci" {
		t.Fatal("expected dedicated disposable loopback database")
	}
	u.User = url.UserPassword(login, password)
	reader, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	reader.SetMaxOpenConns(1)
	reader.SetMaxIdleConns(1)
	t.Cleanup(func() { _ = reader.Close() })
	conn, err := reader.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "SET ROLE "+auditor); err != nil {
		t.Fatal(err)
	}
	var session, effective string
	if err := conn.QueryRowContext(ctx, "SELECT session_user,current_user").Scan(&session, &effective); err != nil ||
		session != login || effective != auditor {
		t.Fatalf("not separate restricted LOGIN: session=%s effective=%s err=%v", session, effective, err)
	}
	for _, domain := range []string{facilityID + "-feed", facilityID + "-cdu"} {
		var watts int64
		if err := conn.QueryRowContext(ctx, `SELECT held_watts::bigint FROM public.compute_facility_capacity_auditor_candidate
			WHERE domain_id=$1 AND accounting_state='RESERVED'`, domain).Scan(&watts); err != nil || watts != 8000 {
			t.Fatalf("aggregate audit domain=%s watts=%d err=%v", domain, watts, err)
		}
	}
	// Require actual privilege denial, not malformed input, a CHECK constraint,
	// a freeze trigger, or the CI administrator's session with SET ROLE.
	for _, query := range []string{
		"SELECT count(*) FROM public.compute_facility_capacity_reservations",
		"SELECT count(*) FROM public.compute_facility_ledger_reconciliation_candidate",
		"SELECT count(*) FROM public.compute_facility_capacity_accounting",
		"SELECT count(*) FROM public.compute_facility_mapping_approvals",
		"SELECT count(*) FROM public.compute_facility_signer_keys",
		"SELECT count(*) FROM public.compute_facility_placement_envelopes",
		"SELECT count(*) FROM ccp_thermal_shadow_candidate.reservations",
		"INSERT INTO public.compute_facility_capacity_reservations (signed_request_digest,signed_approval_receipt) VALUES ('sha256:' || repeat('a',64),'{}'::jsonb)",
		"UPDATE public.compute_facility_capacity_reservations SET watts=watts+1",
		"DELETE FROM public.compute_facility_capacity_reservations",
		"TRUNCATE public.compute_facility_capacity_reservations",
		"UPDATE public.compute_facility_capacity_domains SET operational_watts=operational_watts+1",
		"UPDATE public.compute_facility_mapping_approvals SET revoked_at=clock_timestamp()",
		"UPDATE public.compute_facility_signer_keys SET revoked_at=clock_timestamp()",
		"INSERT INTO ccp_thermal_shadow_candidate.reservations SELECT * FROM ccp_thermal_shadow_candidate.reservations WHERE false",
		"ALTER TABLE public.compute_facility_capacity_reservations DISABLE TRIGGER compute_facility_require_signed_hold",
		"ALTER TABLE ccp_thermal_shadow_candidate.reservations DISABLE TRIGGER facility_cutover_freeze",
		"SET session_replication_role='replica'",
		"SET ROLE postgres",
	} {
		_, err := conn.ExecContext(ctx, query)
		var state interface{ SQLState() string }
		if !errors.As(err, &state) || state.SQLState() != "42501" {
			t.Fatalf("expected privilege denial for %q: %v", query, err)
		}
	}
	t.Log("facility_capacity_auditor=PASS postgres=real login=restricted aggregate=readable raw_receipts=denied raw_writes=denied trigger_bypass=denied admin_role=denied production=false")
}

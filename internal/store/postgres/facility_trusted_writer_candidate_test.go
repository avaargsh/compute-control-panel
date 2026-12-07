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
	const group = "ccp_facility_writer_candidate"
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := pgtest.CleanupRole(cleanup, admin, group); err != nil {
			t.Errorf("drop writer group: %v", err)
		}
	})
	login := "facility_writer_" + randomSuffix(t)
	password := "ci-" + randomSuffix(t)
	if err := pgtest.ExecCatalog(ctx, admin, fmt.Sprintf(`CREATE ROLE %s
		LOGIN PASSWORD '%s' INHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS`, login, password)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := pgtest.CleanupRole(cleanup, admin, login); err != nil {
			t.Errorf("drop writer login: %v", err)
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
		t.Fatalf("writer login=%s effective=%s super=%t err=%v", session, effective, super, err)
	}
	for _, query := range []string{
		"UPDATE public.compute_workloads SET workload_id=workload_id WHERE false",
		"UPDATE public.compute_allocations SET allocation_id=allocation_id WHERE false",
		"UPDATE public.compute_operations SET compute_operation_id=compute_operation_id WHERE false",
		"UPDATE public.compute_facility_placement_envelopes SET allocation_id=allocation_id WHERE false",
		"UPDATE public.compute_facility_capacity_domains SET domain_id=domain_id WHERE false",
		"UPDATE public.compute_facility_mapping_approvals SET facility_id=facility_id WHERE false",
		"UPDATE public.compute_facility_signer_keys SET facility_id=facility_id WHERE false",
		"UPDATE public.compute_facility_telemetry_sources SET domain_id=domain_id WHERE false",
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

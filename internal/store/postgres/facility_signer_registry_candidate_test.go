package postgres

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/jackc/pgx/v5/pgconn"
)

// This uses the database clock and real row locks. A successful initial
// registry check is not an indefinitely valid authorization.
func TestFacilitySignerRegistryExpiryCandidatePostgres(t *testing.T) {
	if os.Getenv("CCP_FACILITY_CROSS_LEDGER_DB_TEST") != "1" {
		t.Skip("requires dedicated disposable candidate database")
	}
	u, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ccp_facility_cross_ledger_ci" {
		t.Fatal("expected dedicated disposable loopback database")
	}
	db := openIntegrationDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var name string
	if err := db.QueryRowContext(ctx, "SELECT current_database()").Scan(&name); err != nil || name != "ccp_facility_cross_ledger_ci" {
		t.Fatal("wrong candidate database")
	}
	facilityID := "signer-expiry-" + randomSuffix(t)
	roles := [4]string{"power-budget", "power-demand", "cooling-budget", "cooling-demand"}
	var signers [4]observation.FacilitySignerAttribution
	begin := func() *sql.Tx {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		return tx
	}
	var expiry time.Time
	if err := db.QueryRowContext(ctx, "SELECT clock_timestamp()+interval '5 seconds'").Scan(&expiry); err != nil {
		t.Fatal(err)
	}
	for i, role := range roles {
		s := observation.FacilitySignerAttribution{
			Role: role, AuthorityID: role + "-owner", KeyID: role + "-key",
			PublicKeySHA256: "sha256:" + strings.Repeat("a", 64),
		}
		signers[i] = s
		if _, err := db.ExecContext(ctx, `INSERT INTO public.compute_facility_signer_keys
			(facility_id,role,authority_id,key_id,public_key_sha256,registration_evidence_digest,valid_from,valid_until)
			VALUES($1,$2,$3,$4,$5,'sha256:' || repeat('b',64),clock_timestamp()-interval '1 minute',$6)`,
			facilityID, s.Role, s.AuthorityID, s.KeyID, s.PublicKeySHA256, expiry); err != nil {
			t.Fatal(err)
		}
	}
	tx := begin()
	defer tx.Rollback()
	if err := lockFacilitySignerRegistryCandidate(ctx, tx, facilityID, signers); err != nil {
		t.Fatalf("initial trust check: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_catalog.pg_sleep(
		GREATEST(0, EXTRACT(EPOCH FROM ($1::timestamptz - pg_catalog.clock_timestamp())))::double precision + 0.02)`, expiry); err != nil {
		t.Fatal(err)
	}
	if err := lockFacilitySignerRegistryCandidate(ctx, tx, facilityID, signers); !errors.Is(err, errFacilityFence) {
		t.Fatalf("expired locked registry accepted: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	fresh := begin()
	if err := lockFacilitySignerRegistryCandidate(ctx, fresh, facilityID, signers); !errors.Is(err, errFacilityFence) {
		_ = fresh.Rollback()
		t.Fatalf("expired registry accepted by fresh transaction: %v", err)
	}
	if err := fresh.Rollback(); err != nil {
		t.Fatal(err)
	}
	// An existing restricted runtime role must not be able to read or
	// provision registry authority, including through bulk SQL.
	for _, query := range []string{
		"SELECT count(*) FROM public.compute_facility_signer_keys",
		"INSERT INTO public.compute_facility_signer_keys SELECT * FROM public.compute_facility_signer_keys",
		"UPDATE public.compute_facility_signer_keys SET revoked_at=clock_timestamp()",
		"DELETE FROM public.compute_facility_signer_keys",
		"TRUNCATE public.compute_facility_signer_keys",
	} {
		restricted := begin()
		if _, err := restricted.ExecContext(ctx, "SET LOCAL ROLE ccp_kueue_job_binding"); err != nil {
			_ = restricted.Rollback()
			t.Fatal(err)
		}
		_, err := restricted.ExecContext(ctx, query)
		_ = restricted.Rollback()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Fatalf("restricted registry access not denied: %s: %v", query, err)
		}
	}
	if _, err := db.ExecContext(ctx, "TRUNCATE public.compute_facility_signer_keys"); err == nil {
		t.Fatal("registry history truncate accepted")
	}
	t.Log("facility_signer_registry_expiry=PASS postgres=real expiry_after_lock=denied fresh_expired=denied restricted_role=denied truncate=denied production=false")
}

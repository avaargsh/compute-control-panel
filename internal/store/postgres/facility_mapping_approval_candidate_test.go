package postgres

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestFacilityMappingApprovalCandidatePostgres(t *testing.T) {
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
	pin := facility.MappingPin{FacilityID: "approval-" + randomSuffix(t), TopologyRevision: "rev-1", TopologyDigest: "sha256:" + strings.Repeat("a", 64)}
	feed := facility.ConstraintScope{Kind: facility.Power, Scope: facility.ScopePowerDomain, ID: "feed"}
	cdu := facility.ConstraintScope{Kind: facility.Cooling, Scope: facility.ScopeCDU, ID: "cdu", SourceID: "source"}
	rows := []facility.MappingEntry{
		{Scope: feed, Domain: facility.Domain{ID: "feed-a", Kind: facility.Power}},
		{Scope: cdu, Domain: facility.Domain{ID: "cdu-a", Kind: facility.Cooling}},
	}
	m, err := facility.NewCanonicalMapping(pin, rows)
	if err != nil {
		t.Fatal(err)
	}
	scopes := []facility.ConstraintScope{feed, cdu}
	begin := func() *sql.Tx {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		return tx
	}
	denied := func(p facility.MappingPin, mapping *facility.CanonicalMapping) {
		t.Helper()
		tx := begin()
		defer tx.Rollback()
		got, receipt, err := lockFacilityMappingApprovalCandidate(ctx, tx, p, mapping, scopes)
		if got != nil || receipt != (facilityMappingApprovalReceipt{}) || !errors.Is(err, errFacilityFence) {
			t.Fatalf("unapproved mapping accepted: %+v %+v %v", got, receipt, err)
		}
	}
	denied(pin, m)
	if _, err := db.ExecContext(ctx, `INSERT INTO public.compute_facility_mapping_approvals
		(facility_id,topology_revision,topology_digest,mapping_digest,authority_id,approval_evidence_digest,valid_until)
		VALUES($1,$2,$3,$4,'fixture-reviewer','sha256:' || repeat('b',64),clock_timestamp()+interval '10 minutes')`,
		pin.FacilityID, pin.TopologyRevision, pin.TopologyDigest, m.Digest()); err != nil {
		t.Fatal(err)
	}
	rows[0].Domain.ID = "substituted-feed"
	substitute, err := facility.NewCanonicalMapping(pin, rows)
	if err != nil {
		t.Fatal(err)
	}
	denied(pin, substitute)
	wrong := pin
	wrong.TopologyRevision = "rev-2"
	denied(wrong, m)
	denied(pin, nil)
	holder := begin()
	defer holder.Rollback()
	got, receipt, err := lockFacilityMappingApprovalCandidate(ctx, holder, pin, m, scopes)
	want := []facility.Domain{{ID: "cdu-a", Kind: facility.Cooling}, {ID: "feed-a", Kind: facility.Power}}
	if err != nil || !reflect.DeepEqual(got, want) || receipt.digest != m.Digest() || receipt.authority != "fixture-reviewer" {
		t.Fatalf("approved mapping=%+v receipt=%+v err=%v", got, receipt, err)
	}
	if err := recheckFacilityMappingApprovalCandidate(ctx, holder, pin, m, scopes, receipt); err != nil {
		t.Fatalf("current approval recheck: %v", err)
	}
	forged := receipt
	forged.evidence = "sha256:" + strings.Repeat("f", 64)
	if err := recheckFacilityMappingApprovalCandidate(ctx, holder, pin, m, scopes, forged); !errors.Is(err, errFacilityFence) {
		t.Fatalf("substituted receipt accepted: %v", err)
	}
	// A concurrent revocation cannot pass the held row lock. Observe the
	// actual PostgreSQL lock wait rather than assuming a timing delay.
	done := make(chan error, 1)
	go func() {
		_, err := db.ExecContext(ctx, `UPDATE public.compute_facility_mapping_approvals SET revoked_at=clock_timestamp()
			WHERE facility_id=$1`, pin.FacilityID)
		done <- err
	}()
	for {
		var waiting bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_stat_activity
			WHERE datname=current_database() AND pid<>pg_backend_pid() AND wait_event_type='Lock'
			AND query LIKE 'UPDATE public.compute_facility_mapping_approvals SET revoked_at=%')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("revocation did not wait: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := holder.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	denied(pin, m)
	for _, query := range []string{
		"UPDATE public.compute_facility_mapping_approvals SET revoked_at=NULL WHERE facility_id=$1",
		"UPDATE public.compute_facility_mapping_approvals SET mapping_digest='sha256:' || repeat('c',64) WHERE facility_id=$1",
		"DELETE FROM public.compute_facility_mapping_approvals WHERE facility_id=$1",
	} {
		if _, err := db.ExecContext(ctx, query, pin.FacilityID); err == nil {
			t.Fatalf("history mutation accepted: %s", query)
		}
	}
	if _, err := db.ExecContext(ctx, "TRUNCATE public.compute_facility_mapping_approvals"); err == nil {
		t.Fatal("approval history truncate accepted")
	}

	// Use the database clock to expire a real approval while its row lock
	// remains held. A successful initial check must not be an indefinite grant.
	shortPin := pin
	shortPin.FacilityID += "-short"
	rows[0].Domain.ID = "feed-a"
	short, err := facility.NewCanonicalMapping(shortPin, rows)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO public.compute_facility_mapping_approvals
		(facility_id,topology_revision,topology_digest,mapping_digest,authority_id,approval_evidence_digest,valid_until)
		VALUES($1,$2,$3,$4,'fixture-reviewer','sha256:' || repeat('b',64),clock_timestamp()+interval '5 seconds')`,
		shortPin.FacilityID, shortPin.TopologyRevision, shortPin.TopologyDigest, short.Digest()); err != nil {
		t.Fatal(err)
	}
	shortTx := begin()
	defer shortTx.Rollback()
	_, shortReceipt, err := lockFacilityMappingApprovalCandidate(ctx, shortTx, shortPin, short, scopes)
	if err != nil {
		t.Fatalf("initial short approval: %v", err)
	}
	if _, err := shortTx.ExecContext(ctx, `SELECT pg_catalog.pg_sleep(
		GREATEST(0, EXTRACT(EPOCH FROM ($1::timestamptz - pg_catalog.clock_timestamp())))::double precision + 0.02)`, shortReceipt.validUntil); err != nil {
		t.Fatal(err)
	}
	if err := recheckFacilityMappingApprovalCandidate(ctx, shortTx, shortPin, short, scopes, shortReceipt); !errors.Is(err, errFacilityFence) {
		t.Fatalf("expired locked approval accepted: %v", err)
	}
	if err := shortTx.Rollback(); err != nil {
		t.Fatal(err)
	}
	denied(shortPin, short)

	// An existing restricted runtime role must not acquire raw approval
	// authority. Each denied statement has its own disposable transaction.
	for _, query := range []string{
		"SELECT count(*) FROM public.compute_facility_mapping_approvals",
		"UPDATE public.compute_facility_mapping_approvals SET revoked_at=clock_timestamp()",
		"DELETE FROM public.compute_facility_mapping_approvals",
		"TRUNCATE public.compute_facility_mapping_approvals",
		"INSERT INTO public.compute_facility_mapping_approvals SELECT * FROM public.compute_facility_mapping_approvals",
	} {
		tx := begin()
		if _, err := tx.ExecContext(ctx, "SET LOCAL ROLE ccp_kueue_job_binding"); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		_, err := tx.ExecContext(ctx, query)
		_ = tx.Rollback()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Fatalf("restricted role did not fail with insufficient privilege: %s: %v", query, err)
		}
	}
	t.Log("facility_mapping_approval_candidate=PASS postgres=real substitution=denied revocation_lock=observed resurrection=denied production=false")
	t.Log("facility_mapping_approval_recheck=PASS postgres=real expiry_after_lock=denied exact_receipt=required restricted_role=denied production=false")
}


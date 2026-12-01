package postgres

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// Candidate tables are committed only inside a dedicated disposable database
// created by Hosted CI. Never run this test against the deployment database.
func TestVersionedPoolCandidateConcurrency(t *testing.T) {
	dsn := os.Getenv("CCP_VERSIONED_POOL_CI_DSN")
	if dsn == "" {
		t.Skip("requires dedicated disposable candidate database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Path != "/ccp_versioned_pool_ci" || u.Hostname() != "127.0.0.1" {
		t.Fatal("expected disposable loopback candidate database")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	var name string
	if err := db.QueryRowContext(ctx, "SELECT current_database()").Scan(&name); err != nil || name != "ccp_versioned_pool_ci" {
		t.Fatal("wrong database")
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	exec := func(tx *sql.Tx, statement string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec(tx, `INSERT INTO public.compute_accelerator_revisions(tenant_id,accelerator_id,revision,spec,spec_digest,created_by)
		VALUES('race-tenant','gpu-a',1,'{"schema_version":1,"vendor":"fixture","model":"a","capabilities":{}}',$1,'fixture')`, digest)
	exec(tx, `INSERT INTO public.compute_accelerators(tenant_id,accelerator_id,state,current_revision,version,created_by,updated_by,last_action,last_reason_code)
		VALUES('race-tenant','gpu-a','DRAFT',1,1,'fixture','fixture','CREATED','CREATED')`)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name         string
		publishFirst bool
		isolation    sql.IsolationLevel
		wantState    string
	}{
		{"publish_first", true, sql.LevelReadCommitted, "55000"},
		{"edge_first", false, sql.LevelReadCommitted, ""},
		{"edge_first_repeatable_read", false, sql.LevelRepeatableRead, "40001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setup, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer setup.Rollback()
			empty := `{"schema_version":1,"provider_refs":[],"accelerator_refs":[]}`
			spec := `{"schema_version":1,"provider_refs":[],"accelerator_refs":[{"accelerator_id":"gpu-a","revision":1}]}`
			if tc.publishFirst {
				spec = empty
			}
			exec(setup, `INSERT INTO public.compute_pool_revisions(tenant_id,pool_id,revision,spec,spec_digest,created_by)
				VALUES('race-tenant',$1,1,$2::jsonb,$3,'fixture'),('race-tenant',$1,2,$4::jsonb,$3,'fixture')`, tc.name, empty, digest, spec)
			exec(setup, `INSERT INTO public.compute_pools(tenant_id,pool_id,state,current_revision,version,created_by,updated_by,last_action,last_reason_code)
				VALUES('race-tenant',$1,'DRAFT',1,1,'fixture','fixture','CREATED','CREATED')`, tc.name)
			if err := setup.Commit(); err != nil {
				t.Fatal(err)
			}

			first, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer first.Rollback()
			second, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: tc.isolation})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = first.Rollback()
				_ = second.Rollback()
			}()
			var firstPID, secondPID int
			if err := first.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&firstPID); err != nil {
				t.Fatal(err)
			}
			if err := second.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&secondPID); err != nil {
				t.Fatal(err)
			}
			publish := `UPDATE public.compute_pools SET current_revision=2,version=2,last_action='REVISION_PUBLISHED',last_reason_code='PUBLISHED'
				WHERE tenant_id='race-tenant' AND pool_id=$1 AND version=1`
			edge := `INSERT INTO public.compute_pool_accelerator_revision_refs(tenant_id,pool_id,pool_revision,accelerator_id,accelerator_revision)
				VALUES('race-tenant',$1,2,'gpu-a',1)`
			a, b := edge, publish
			if tc.publishFirst {
				a, b = publish, edge
			}
			exec(first, a, tc.name)
			result := make(chan error, 1)
			go func() {
				_, err := second.ExecContext(ctx, b, tc.name)
				result <- err
			}()
			// Do not infer lock contention from elapsed time. Require PostgreSQL
			// itself to report the exact first backend blocking the second.
			deadline := time.Now().Add(5 * time.Second)
			for {
				var blocked bool
				if err := db.QueryRowContext(ctx, "SELECT $1::integer = ANY(pg_catalog.pg_blocking_pids($2::integer))", firstPID, secondPID).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if blocked {
					break
				}
				select {
				case err := <-result:
					t.Fatalf("second write completed before lock fence: %v", err)
				default:
				}
				if time.Now().After(deadline) {
					t.Fatal("PostgreSQL did not report expected blocking backend")
				}
				time.Sleep(20 * time.Millisecond)
			}
			if err := first.Commit(); err != nil {
				t.Fatal(err)
			}
			err = <-result
			if tc.wantState == "" {
				if err != nil {
					t.Fatal(err)
				}
				if err := second.Commit(); err != nil {
					t.Fatal(err)
				}
			} else {
				if err == nil || hostSessionSQLState(err) != tc.wantState {
					t.Fatalf("expected %s, got %v", tc.wantState, err)
				}
				_ = second.Rollback()
			}
			var sealed bool
			var current, edges, audit int
			if err := db.QueryRowContext(ctx, `SELECT r.sealed,p.current_revision,
				(SELECT count(*) FROM public.compute_pool_accelerator_revision_refs e WHERE e.tenant_id=p.tenant_id AND e.pool_id=p.pool_id AND e.pool_revision=2),
				(SELECT count(*) FROM public.compute_resource_lifecycle_audit a WHERE a.tenant_id=p.tenant_id AND a.resource_kind='COMPUTE_POOL' AND a.resource_id=p.pool_id)
				FROM public.compute_pools p JOIN public.compute_pool_revisions r ON r.tenant_id=p.tenant_id AND r.pool_id=p.pool_id AND r.revision=2
				WHERE p.tenant_id='race-tenant' AND p.pool_id=$1`, tc.name).Scan(&sealed, &current, &edges, &audit); err != nil {
				t.Fatal(err)
			}
			wantEdges := 1
			if tc.publishFirst {
				wantEdges = 0
			}
			wantCurrent, wantAudit := 2, 2
			if tc.wantState == "40001" {
				wantCurrent, wantAudit = 1, 1
			}
			if sealed != (wantCurrent == 2) || current != wantCurrent || edges != wantEdges || audit != wantAudit {
				t.Fatalf("inconsistent graph: sealed=%t current=%d edges=%d audit=%d", sealed, current, edges, audit)
			}
		})
	}
	// Existing restricted service login must not gain rights from candidate DDL.
	u.User = url.UserPassword("ccp_host_session_writer", "host-session-ci-only")
	restricted, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer restricted.Close()
	var role string
	if err := restricted.QueryRowContext(ctx, "SELECT current_user").Scan(&role); err != nil || role != "ccp_host_session_writer" {
		t.Fatal("restricted login not established")
	}
	for _, statement := range []string{
		"SELECT * FROM public.compute_pools",
		"UPDATE public.compute_pool_revisions SET sealed=TRUE WHERE false",
		"INSERT INTO public.compute_resource_lifecycle_audit DEFAULT VALUES",
		"TRUNCATE public.compute_pool_accelerator_revision_refs",
	} {
		if _, err := restricted.ExecContext(ctx, statement); hostSessionSQLState(err) != "42501" {
			t.Fatalf("restricted login unexpectedly permitted %q: %v", statement, err)
		}
	}
	t.Log("versioned_pool_concurrency=PASS postgres=real lock=observed restricted_login=denied production_grant=false")
}

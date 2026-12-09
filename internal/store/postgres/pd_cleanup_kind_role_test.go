package postgres

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/jackc/pgx/v5/pgconn"
)

// Provision only inside the explicit disposable Kind+PG fixture. The DBA
// creates the group, applies the candidate transaction and binds real LOGINs.
// The child processes get only the restricted journal DSN.
func provisionPDCleanupKindRole(t *testing.T, ctx context.Context, admin *sql.DB, owner PDIntentOwner,
	poolID string, cleanup operation.Operation, intentID string) string {
	t.Helper()
	const group = "ccp_pd_cleanup_worker"
	const worker = "ccp_pd_cleanup_worker_smoke"
	const wrong = "ccp_pd_cleanup_worker_wrong"
	const unbound = "ccp_pd_cleanup_worker_unbound"
	const password = "pd-cleanup-worker-ci-only"
	const attrs = " NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS"
	base, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil || base.Host == "" {
		t.Fatal("requires disposable PostgreSQL URL")
	}
	loginDSN := func(login, pass string) string {
		u := *base
		u.User = url.UserPassword(login, pass)
		return u.String()
	}
	candidate, err := os.ReadFile("../../../migrations/candidates/pd_cleanup_worker_role.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := admin.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "CREATE ROLE "+group+" NOLOGIN"+attrs); err != nil {
		t.Fatal(err)
	}
	for _, login := range []string{worker, wrong, unbound} {
		if _, err := tx.ExecContext(ctx, "CREATE ROLE "+login+" LOGIN PASSWORD '"+password+"'"+attrs); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, "GRANT "+group+" TO "+login+" WITH INHERIT TRUE, SET FALSE, ADMIN FALSE"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.ExecContext(ctx, string(candidate)); err != nil {
		t.Fatalf("PD cleanup candidate SQL: %v", err)
	}
	const bind = `INSERT INTO public.compute_pd_cleanup_worker_bindings
		(login_role,login_name,tenant_id,project_id,owner_service,owner_resource_type,owner_resource_id,
		 provider_id,pool_id,target_resource_id)
		SELECT oid,rolname,$2,$3,$4,$5,$6,$7,$8,$9 FROM pg_catalog.pg_roles WHERE rolname=$1`
	if _, err := tx.ExecContext(ctx, bind, worker, owner.TenantID, owner.ProjectID, owner.Service,
		owner.ResourceType, owner.ResourceID, cleanup.ProviderID, poolID, cleanup.TargetResourceID); err != nil {
		t.Fatal(err)
	}
	// Same tenant/project/provider/pool, wrong exact JobSet name.
	if _, err := tx.ExecContext(ctx, bind, wrong, owner.TenantID, owner.ProjectID, owner.Service,
		owner.ResourceType, owner.ResourceID, cleanup.ProviderID, poolID, "ccp-pd-paired-smoke/other-jobset"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	open := func(dsn string) *sql.DB {
		t.Helper()
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	dsn := loginDSN(worker, password)
	r, journal, err := OpenRestrictedPDCleanupRepository(ctx, dsn, owner, cleanup.ProviderID, poolID, cleanup.TargetResourceID)
	if err != nil {
		t.Fatal("restricted mapped PD journal bootstrap rejected")
	}
	defer journal.Close()
	if got, err := r.GetAcceptedPDCleanupEvent(ctx, owner, pdCleanupEventID(intentID)); err != nil || got.Operation != cleanup {
		t.Fatalf("restricted accepted event: %+v %v", got, err)
	}
	if ids, err := r.ListAcceptedPDCleanupWakeups(ctx, owner, cleanup.ProviderID, poolID, cleanup.TargetResourceID, "", 10); err != nil || len(ids) != 1 || ids[0] != pdCleanupEventID(intentID) {
		t.Fatalf("restricted wake-up scan: %v %v", ids, err)
	}
	for _, bad := range []string{"", os.Getenv("DATABASE_URL"), os.Getenv("CCP_PD_KIND_BINDING_DSN"),
		loginDSN(unbound, password), loginDSN(wrong, password),
		loginDSN("ccp_delete_worker_smoke", "delete-worker-ci-only")} {
		if _, out, err := OpenRestrictedPDCleanupRepository(ctx, bad, owner, cleanup.ProviderID, poolID, cleanup.TargetResourceID); !errors.Is(err, ErrPDCleanupWorkerRole) || out != nil {
			if out != nil {
				_ = out.Close()
			}
			t.Fatal("invalid journal login accepted")
		}
	}
	// Direct SQL, independent of Go owner arguments, sees only the two
	// canonical operations, despite other historical operations in the DB.
	var count int
	if err := journal.QueryRowContext(ctx, "SELECT count(compute_operation_id) FROM public.compute_operations").Scan(&count); err != nil || count != 2 {
		t.Fatalf("restricted operation scope: count=%d err=%v", count, err)
	}
	if err := journal.QueryRowContext(ctx, "SELECT count(compute_operation_id) FROM public.compute_operations WHERE tenant_id<>$1", owner.TenantID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("cross-tenant read: count=%d err=%v", count, err)
	}
	for _, login := range []string{wrong, unbound} {
		other := open(loginDSN(login, password))
		if err := other.QueryRowContext(ctx, "SELECT count(compute_operation_id) FROM public.compute_operations").Scan(&count); err != nil || count != 0 {
			t.Fatalf("wrong/unmapped login observed operations: %d %v", count, err)
		}
	}
	wrongScope := open(loginDSN(wrong, password))
	if _, err := admin.ExecContext(ctx, `UPDATE public.compute_pd_cleanup_worker_bindings
        SET target_resource_id=$2,owner_resource_id=$3 WHERE login_name=$1`, wrong, cleanup.TargetResourceID, owner.ResourceID+"-wrong"); err != nil {
		t.Fatal(err)
	}
	if err := wrongScope.QueryRowContext(ctx, "SELECT count(compute_operation_id) FROM public.compute_operations").Scan(&count); err != nil || count != 0 {
		t.Fatalf("wrong owner observed operations: %d %v", count, err)
	}
	if _, err := admin.ExecContext(ctx, `UPDATE public.compute_pd_cleanup_worker_bindings
        SET owner_resource_id=$2,tenant_id=$3 WHERE login_name=$1`, wrong, owner.ResourceID, owner.TenantID+"-wrong"); err != nil {
		t.Fatal(err)
	}
	if err := wrongScope.QueryRowContext(ctx, "SELECT count(compute_operation_id) FROM public.compute_operations").Scan(&count); err != nil || count != 0 {
		t.Fatalf("wrong tenant observed operations: %d %v", count, err)
	}
	// The ordinary DELETE group still works on its old RLS scope and has
	// no ability to update this reserved PD cleanup.
	ordinary := open(loginDSN("ccp_delete_worker_smoke", "delete-worker-ci-only"))
	if err := ordinary.QueryRowContext(ctx, "SELECT count(compute_operation_id) FROM public.compute_operations WHERE compute_operation_id='ccp-kind-relist-delete'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("ordinary DELETE ACL regressed: %d %v", count, err)
	}
	if res, err := ordinary.ExecContext(ctx, "UPDATE public.compute_operations SET updated_at=clock_timestamp() WHERE compute_operation_id=$1", cleanup.ID); err != nil {
		t.Fatal(err)
	} else if n, err := res.RowsAffected(); err != nil || n != 0 {
		t.Fatalf("ordinary DELETE mutated reserved cleanup: %d %v", n, err)
	}
	denied := func(statement string, args ...any) {
		t.Helper()
		_, err := journal.ExecContext(ctx, statement, args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Fatalf("expected explicit privilege/RLS denial: %s: %v", statement, err)
		}
	}
	denied("SET ROLE ccp_pd_cleanup_worker")
	denied("SET session_replication_role=replica")
	denied("UPDATE public.compute_workloads SET updated_at=clock_timestamp() WHERE workload_id=$1", cleanup.WorkloadID)
	denied("UPDATE public.compute_allocations SET updated_at=clock_timestamp() WHERE allocation_id=$1", cleanup.AllocationID)
	denied("UPDATE public.compute_pd_intent_fences SET fence_version=fence_version+1 WHERE workload_id=$1", cleanup.WorkloadID)
	denied("UPDATE public.compute_operations SET updated_at=clock_timestamp() WHERE compute_operation_id=$1", "pd-operation-"+intentID)
	denied("UPDATE public.compute_operations SET target_resource_uid='replacement' WHERE compute_operation_id=$1", cleanup.ID)
	denied("DELETE FROM public.compute_operations WHERE compute_operation_id=$1", cleanup.ID)
	denied("SELECT tenant_id FROM public.compute_pd_cleanup_worker_bindings")
	denied("UPDATE public.compute_outbox_events SET delivery_state='PUBLISHED' WHERE event_id=$1", pdCleanupEventID(intentID))
	denied("UPDATE public.kueue_job_create_pins SET job_uid='replacement' WHERE operation_id=$1", "pd-operation-"+intentID)
	denied(`INSERT INTO public.compute_outbox_events(event_id,producer,event_type,schema_version,tenant_id,aggregate_type,aggregate_id,aggregate_version,
		occurred_at,correlation_id,causation_id,payload,delivery_state)
		SELECT 'forged-cleanup-acceptance',producer,event_type,schema_version,tenant_id,aggregate_type,aggregate_id,aggregate_version+1,
		clock_timestamp(),'forged',causation_id,payload,'PENDING' FROM public.compute_outbox_events WHERE event_id=$1`, pdCleanupEventID(intentID))
	// Revoking the DB mapping leaves no rows visible even to an already
	// connected login. Restore the fixture mapping before real dispatch.
	if _, err := admin.ExecContext(ctx, "DELETE FROM public.compute_pd_cleanup_worker_bindings WHERE login_name=$1", worker); err != nil {
		t.Fatal(err)
	}
	if err := journal.QueryRowContext(ctx, "SELECT count(compute_operation_id) FROM public.compute_operations").Scan(&count); err != nil || count != 0 {
		t.Fatalf("revoked mapping still visible: %d %v", count, err)
	}
	if _, err := admin.ExecContext(ctx, bind, worker, owner.TenantID, owner.ProjectID, owner.Service,
		owner.ResourceType, owner.ResourceID, cleanup.ProviderID, poolID, cleanup.TargetResourceID); err != nil {
		t.Fatal(err)
	}
	t.Log("pd_cleanup_role_isolation=PASS login=restricted scope=exact cross_tenant=denied wrong_target=denied wrong_owner=denied wrong_tenant=denied unbound=denied admin_bootstrap=denied role_switch=denied source_write=denied allocation_write=denied create_write=denied acceptance_write=denied mapping_revocation=denied ordinary_delete=preserved")
	return dsn
}

package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/migrate"
	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/pgtest"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/recovery"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	"github.com/jackc/pgx/v5/pgconn"
)

// TestAcceptedDeleteWorkerRolePostgres applies the candidate solely to a new,
// separately migrated database. Real LOGIN connections execute the existing
// dispatcher; no production schema is changed and no SET/GUC impersonation
// serves as the authentication boundary.
func TestAcceptedDeleteWorkerRolePostgres(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" || os.Getenv("CCP_DELETE_WORKER_ROLE_CI") != "1" {
		t.Skip("requires explicit disposable database/role fixture (CCP_DELETE_WORKER_ROLE_CI=1)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var seed [8]byte
	if _, err := rand.Read(seed[:]); err != nil {
		t.Fatal(err)
	}
	suffix := hex.EncodeToString(seed[:])
	const group = "ccp_delete_worker"
	database := "ccp_delete_worker_" + suffix
	loginA, loginB, unbound, nonworker := "ccp_dw_a_"+suffix, "ccp_dw_b_"+suffix, "ccp_dw_u_"+suffix, "ccp_dw_n_"+suffix
	base, err := url.Parse(dsn)
	if err != nil || base.Host == "" {
		t.Fatal("requires a PostgreSQL URL")
	}
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	createRole := func(role, attrs string) {
		t.Helper()
		if err := pgtest.ExecCatalog(ctx, admin, "CREATE ROLE "+role+" "+attrs); err != nil {
			t.Fatalf("provision isolated role %s: %v", role, err)
		}
		t.Cleanup(func() {
			clean, stop := context.WithTimeout(context.Background(), 15*time.Second)
			defer stop()
			if err := pgtest.ExecCatalog(clean, admin, "DROP ROLE "+role); err != nil {
				t.Errorf("drop isolated role %s: %v", role, err)
			}
		})
	}
	const restricted = " NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS"
	createRole(group, "NOLOGIN"+restricted)
	for _, login := range []string{loginA, loginB, unbound} {
		createRole(login, "LOGIN PASSWORD 'delete-worker-ci-only'"+restricted)
		if err := pgtest.ExecCatalog(ctx, admin, "GRANT "+group+" TO "+login+" WITH INHERIT TRUE, SET FALSE, ADMIN FALSE"); err != nil {
			t.Fatal(err)
		}
	}
	createRole(nonworker, "LOGIN PASSWORD 'delete-worker-ci-only'"+restricted)
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+database); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		clean, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		if _, err := admin.ExecContext(clean, "DROP DATABASE "+database+" WITH (FORCE)"); err != nil {
			t.Errorf("drop isolated database: %v", err)
		}
	})
	open := func(login string) *sql.DB {
		t.Helper()
		databaseURL := *base
		databaseURL.Path, databaseURL.RawPath = "/"+database, ""
		if login != "" {
			databaseURL.User = url.UserPassword(login, "delete-worker-ci-only")
		}
		db, err := sql.Open("pgx", databaseURL.String())
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	db := open("")
	migrations, err := migrate.Load(os.DirFS("../../migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrate.Apply(ctx, db, migrations); err != nil {
		t.Fatal(err)
	}
	candidate, err := os.ReadFile("../../migrations/candidates/delete_worker_role.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, string(candidate)); err != nil {
		t.Fatalf("candidate SQL: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	const tenantA, tenantB = "tenant-delete-a", "tenant-delete-b"
	for _, binding := range []struct{ login, tenant string }{{loginA, tenantA}, {loginB, tenantB}} {
		if _, err := db.ExecContext(ctx, `INSERT INTO public.compute_delete_worker_tenants(login_role,login_name,tenant_id)
			SELECT oid,rolname,$2 FROM pg_catalog.pg_roles WHERE rolname=$1`, binding.login, binding.tenant); err != nil {
			t.Fatal(err)
		}
	}
	// A pre-existing non-worker grant retains its semantics. The group
	// candidate does not redefine other services' authorization.
	if _, err := db.ExecContext(ctx, "GRANT SELECT (compute_operation_id) ON public.compute_operations TO "+nonworker); err != nil {
		t.Fatal(err)
	}
	a, b, u, n := open(loginA), open(loginB), open(unbound), open(nonworker)
	for _, login := range []struct {
		db           *sql.DB
		name, tenant string
	}{{a, loginA, tenantA}, {b, loginB, tenantB}, {u, unbound, ""}} {
		var current, session string
		var scope sql.NullString
		var elevated bool
		if err := login.db.QueryRowContext(ctx, `SELECT current_user,session_user,public.compute_delete_worker_tenant(),
			rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb FROM pg_catalog.pg_roles WHERE rolname=current_user`).
			Scan(&current, &session, &scope, &elevated); err != nil || current != login.name || session != login.name || elevated ||
			scope.String != login.tenant || scope.Valid != (login.tenant != "") {
			t.Fatalf("bad real login scope: role=%q session=%q scope=%v elevated=%t err=%v", current, session, scope, elevated, err)
		}
	}
	repo, err := postgres.NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	reg := relistProviderRegistration()
	if _, created, err := repo.RegisterProvider(ctx, reg); err != nil || !created {
		t.Fatalf("register Provider: %t %v", created, err)
	}
	unrelated := reg
	unrelated.ProviderID += "-unused"
	if _, created, err := repo.RegisterProvider(ctx, unrelated); err != nil || !created {
		t.Fatalf("register unrelated Provider: %t %v", created, err)
	}
	fake := provider.NewFakeProvider()
	config := map[string]recovery.RegisteredProvider{reg.ProviderID: {
		Adapter: fake, ClusterScope: reg.ClusterScope, Source: reg.AdapterSource,
		AdapterVersion: reg.AdapterVersion, CapabilityDigest: reg.CapabilityDigest,
	}}
	worker, err := recovery.NewWorker(repo, config)
	if err != nil {
		t.Fatal(err)
	}
	type fixture struct {
		create, remove operation.Operation
		eventID        string
	}
	accept := func(tenant, label string) fixture {
		t.Helper()
		p, err := relistAcceptanceParams()
		if err != nil {
			t.Fatal(err)
		}
		p.Workload.TenantID = tenant
		p.Workload.WorkloadID += label
		p.Workload.EventID += label
		p.Workload.IdempotencyKey += label
		p.AllocationID += label
		p.Operation.TenantID = tenant
		p.Operation.WorkloadID = p.Workload.WorkloadID
		p.Operation.AllocationID = p.AllocationID
		p.Operation.ID += label
		p.Operation.IdempotencyKey += label
		p.OperationEventID += label
		req, _, err := submitRelistCreate(ctx, repo, fake, p)
		if err != nil {
			t.Fatal(err)
		}
		create, err := worker.RecoverUnknown(ctx, tenant, req.OperationID, "fixture-create", time.Minute)
		if err != nil || create.Status != operation.Succeeded {
			t.Fatalf("CREATE recover: %s %v", create.Status, err)
		}
		input := postgres.AcceptWorkloadDeleteParams{
			Scope: postgres.WorkloadDeleteScope{ProjectID: p.Workload.ProjectID, OwnerService: p.Workload.OwnerService,
				OwnerResourceType: p.Workload.OwnerResourceType, OwnerResourceID: p.Workload.OwnerResourceID},
			Operation: operation.Operation{
				ID: "delete-worker-" + label, TenantID: tenant, WorkloadID: create.WorkloadID, ProviderID: create.ProviderID,
				IdempotencyKey: "delete-key-" + label, RequestDigest: create.RequestDigest, Generation: create.Generation + 1,
				Version: 1, Kind: operation.Delete, Status: operation.Pending,
				TargetResourceID: create.ProviderResourceID, TargetResourceUID: create.ProviderResourceUID,
			},
			CreateOperationID: create.ID, WorkloadEventID: "delete-workload-" + label,
			OperationEventID: "delete-event-" + label, CorrelationID: "delete-correlation-" + label,
		}
		remove, accepted, err := repo.AcceptWorkloadDelete(ctx, input)
		if err != nil || !accepted {
			t.Fatalf("DELETE acceptance: %t %v", accepted, err)
		}
		return fixture{create, remove, input.OperationEventID}
	}
	own, other := accept(tenantA, "a"), accept(tenantB, "b")
	recorded := own.remove
	recorded.ID += "-recorded"
	recorded.IdempotencyKey += "-recorded"
	recorded.RequestDigest, err = postgres.DigestRequest([]byte(`{"fixture":"recorded-only"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, accepted, err := repo.CreateOperation(ctx, recorded, "recorded-only", "recorded-only"); err != nil || !accepted {
		t.Fatalf("recorded-only fixture: %t %v", accepted, err)
	}

	denied := func(conn *sql.DB, query string, args ...any) {
		t.Helper()
		_, err := conn.ExecContext(ctx, query, args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Fatalf("expected privilege/RLS denial for %s: %v", query, err)
		}
	}
	zero := func(conn *sql.DB, query string, args ...any) {
		t.Helper()
		result, err := conn.ExecContext(ctx, query, args...)
		if err != nil {
			t.Fatal(err)
		}
		count, err := result.RowsAffected()
		if err != nil || count != 0 {
			t.Fatalf("out-of-scope UPDATE affected %d rows: %s %v", count, query, err)
		}
	}
	// No caller-provided GUC or role switch changes the bound tenant.
	if _, err := a.ExecContext(ctx, "SET ccp.tenant_id='tenant-delete-b'"); err != nil {
		t.Fatal(err)
	}
	denied(a, "SET ROLE "+group)
	denied(a, "SET SESSION AUTHORIZATION "+loginB)
	if _, err := a.ExecContext(ctx, "SET row_security=off"); err != nil {
		t.Fatal(err)
	}
	denied(a, "SELECT compute_operation_id FROM public.compute_operations")
	if _, err := a.ExecContext(ctx, "RESET row_security"); err != nil {
		t.Fatal(err)
	}
	denied(a, "SELECT tenant_id FROM public.compute_delete_worker_tenants")
	denied(a, "UPDATE public.compute_delete_worker_tenants SET tenant_id=$1", tenantB)
	denied(a, "UPDATE public.compute_operations SET tenant_id=$1 WHERE compute_operation_id=$2", tenantB, own.remove.ID)
	denied(a, "UPDATE public.compute_operations SET target_resource_uid='forged' WHERE compute_operation_id=$1", own.remove.ID)
	denied(a, "UPDATE public.compute_workloads SET desired_state='ACTIVE' WHERE workload_id=$1", own.remove.WorkloadID)
	denied(a, "UPDATE public.compute_allocations SET phase='RELEASED' WHERE allocation_id=$1", own.create.AllocationID)
	denied(a, "UPDATE public.compute_workloads SET updated_at=clock_timestamp() WHERE workload_id=$1", own.remove.WorkloadID)
	denied(a, "UPDATE public.compute_allocations SET updated_at=clock_timestamp() WHERE allocation_id=$1", own.create.AllocationID)
	denied(a, "UPDATE public.compute_providers SET state='DRAINING' WHERE provider_id=$1", reg.ProviderID)
	denied(a, "UPDATE public.compute_outbox_events SET delivery_state='PUBLISHED' WHERE event_id=$1", own.eventID)
	denied(a, "DELETE FROM public.compute_outbox_events WHERE event_id=$1", own.eventID)
	denied(a, "TRUNCATE public.compute_operations")
	for _, id := range []string{own.create.ID, recorded.ID, other.remove.ID} {
		zero(a, "UPDATE public.compute_operations SET version=version+1 WHERE compute_operation_id=$1", id)
	}
	zero(u, "UPDATE public.compute_operations SET version=version+1 WHERE compute_operation_id=$1", own.remove.ID)
	denied(a, `INSERT INTO public.compute_outbox_events(event_id,producer,event_type,schema_version,tenant_id,aggregate_type,
		aggregate_id,aggregate_version,occurred_at,correlation_id,payload,delivery_state)
		VALUES('forged','compute-control-panel','compute.operation.pending.v1',1,$1,'compute_operation',$2,1,clock_timestamp(),'forged','{}','PENDING')`, tenantA, recorded.ID)
	denied(a, `INSERT INTO public.compute_resource_observations(observation_id,tenant_id,workload_id,compute_operation_id,
		provider_id,desired_generation,resource_kind,result,source,adapter_version,observed_at,details)
		VALUES('forged',$1,$2,$3,$4,$5,'device.release','UNKNOWN',$6,$7,clock_timestamp(),'{}')`,
		tenantA, own.remove.WorkloadID, own.remove.ID, reg.ProviderID, int64(own.remove.Generation), reg.AdapterSource, reg.AdapterVersion)

	for _, test := range []struct {
		conn   *sql.DB
		tenant string
		count  int
	}{{a, tenantA, 3}, {b, tenantB, 2}, {u, tenantA, 0}} {
		var count int
		if err := test.conn.QueryRowContext(ctx, "SELECT count(compute_operation_id) FROM public.compute_operations").Scan(&count); err != nil || count != test.count {
			t.Fatalf("unfiltered SQL visibility %s: count=%d want=%d %v", test.tenant, count, test.count, err)
		}
	}
	var total int
	if err := n.QueryRowContext(ctx, "SELECT count(compute_operation_id) FROM public.compute_operations").Scan(&total); err != nil || total != 5 {
		t.Fatalf("non-worker ACL changed: count=%d err=%v", total, err)
	}
	for _, test := range []struct {
		conn  *sql.DB
		count int
	}{{a, 1}, {b, 1}, {u, 0}} {
		var count int
		if err := test.conn.QueryRowContext(ctx, "SELECT count(provider_id) FROM public.compute_providers").Scan(&count); err != nil || count != test.count {
			t.Fatalf("Provider visibility exceeds bound tenant: %d want=%d err=%v", count, test.count, err)
		}
	}
	// The same production-facing dispatcher and periodic runner use the
	// restricted login, including FOR SHARE row locks and atomic evidence.
	run := func(conn *sql.DB, f fixture, foreign fixture) {
		t.Helper()
		scoped, err := postgres.NewRepository(conn)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := scoped.GetOperation(ctx, foreign.remove.TenantID, foreign.remove.ID); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("foreign operation visible: %v", err)
		}
		d, err := recovery.NewDeleteDispatcher(scoped, config)
		if err != nil {
			t.Fatal(err)
		}
		if rows, err := d.SweepPage(ctx, foreign.remove.TenantID, "", "foreign", time.Minute, 10); err != nil || len(rows) != 0 {
			t.Fatalf("foreign sweep visible: %v %v", rows, err)
		}
		if _, err := d.ReconcileEvent(ctx, foreign.remove.TenantID, foreign.eventID, "foreign", time.Minute); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("foreign event resolved: %v", err)
		}
		loop, stop := context.WithCancel(ctx)
		defer stop()
		var reports int
		err = d.RunSweep(loop, recovery.DeleteSweepConfig{
			TenantID: f.remove.TenantID, Owner: "restricted-worker", LeaseTTL: time.Minute,
			PageTimeout: 5 * time.Second, Interval: 10 * time.Millisecond, PageSize: 10,
		}, func(rows []recovery.DeleteWakeupResult, err error) {
			reports++
			if err != nil || len(rows) != 1 || rows[0].Err != nil || rows[0].EventID != f.eventID {
				t.Fatalf("restricted sweep: %+v err=%v", rows, err)
			}
			want := operation.Unknown
			if reports == 2 {
				want = operation.Succeeded
			}
			if rows[0].Operation.Status != want || reports > 2 {
				t.Fatalf("restricted recovery status %s want %s", rows[0].Operation.Status, want)
			}
			if reports == 2 {
				stop()
			}
		})
		if !errors.Is(err, context.Canceled) || reports != 2 {
			t.Fatalf("runner verdict: reports=%d err=%v", reports, err)
		}
	}
	run(a, own, other)
	if o, err := repo.GetOperation(ctx, tenantB, other.remove.ID); err != nil || o.Status != operation.Pending {
		t.Fatalf("foreign operation affected: %s %v", o.Status, err)
	}
	run(b, other, own)
	for _, f := range []fixture{own, other} {
		details, err := repo.GetWorkloadDetails(ctx, f.remove.TenantID, f.remove.WorkloadID)
		if err != nil || details.Workload.ObservedPhase != "RELEASING" || len(details.Allocations) != 1 || details.Allocations[0].Phase != "RELEASING" {
			t.Fatalf("worker promoted resource release: %v", err)
		}
		var inspections, events int
		if err := db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM public.compute_resource_observations WHERE compute_operation_id=$1 AND operation_result='TARGET_ABSENT'),
			(SELECT count(*) FROM public.compute_outbox_events WHERE aggregate_id=$1 AND event_type='compute.operation.reconciled.v1' AND delivery_state='PENDING')`, f.remove.ID).Scan(&inspections, &events); err != nil || inspections != 1 || events != 1 {
			t.Fatalf("durable inspection/outbox mismatch: %d/%d %v", inspections, events, err)
		}
	}
	zero(a, "UPDATE public.compute_operations SET version=version+1 WHERE compute_operation_id=$1", own.remove.ID)
	if got, err := repo.GetOperation(ctx, tenantA, recorded.ID); err != nil || got.Status != operation.Pending || got.Version != 1 {
		t.Fatalf("recorded-only operation modified: %+v %v", got, err)
	}
	denied(a, "DELETE FROM public.compute_resource_observations WHERE compute_operation_id=$1", own.remove.ID)
	// Removing the binding revokes subsequent statements, even on the same
	// authenticated pooled connection. The tenant cannot restore it.
	if _, err := db.ExecContext(ctx, "DELETE FROM public.compute_delete_worker_tenants WHERE login_name=$1", loginA); err != nil {
		t.Fatal(err)
	}
	if err := a.QueryRowContext(ctx, "SELECT count(compute_operation_id) FROM public.compute_operations").Scan(&total); err != nil || total != 0 {
		t.Fatalf("revoked binding remained visible: %d %v", total, err)
	}
	t.Log("accepted_delete_worker_role_pg=PASS postgres=real database=isolated login=restricted tenants=2 unbound=denied guc=ignored role_switch=denied rls_bypass=denied provider_scope=verified nonworker_acl=preserved revoked=denied accepted_only=true projection_writes=denied authority_writes=denied recovery=SUCCEEDED release=RELEASING production_grant=false physical_gpu=false")
}

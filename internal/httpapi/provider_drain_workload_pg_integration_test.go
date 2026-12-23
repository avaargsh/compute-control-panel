package httpapi

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/pgtest"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

// The fixture deliberately holds a stale selection across a committed Drain.
// This is not a production selector, Guard permit implementation or readiness
// claim: the registry's existing transaction is the authoritative fence.
type providerDrainRaceSelector struct {
	selection WorkloadProviderSelection
	selected  chan struct{}
	resume    chan struct{}
	calls     atomic.Int32
}

func (s *providerDrainRaceSelector) SelectProvider(ctx context.Context, _ WorkloadPrincipal, _ workloadintent.WorkloadCreateRequest) (WorkloadProviderSelection, error) {
	if s.calls.Add(1) == 3 {
		close(s.selected)
		select {
		case <-s.resume:
		case <-ctx.Done():
			return WorkloadProviderSelection{}, ctx.Err()
		}
	}
	return s.selection, nil
}

// TestProviderDrainWorkloadRestrictedPostgres joins the existing unmounted
// Provider and Workload handlers through real TLS and independent PG logins.
// Only setup/audit verification uses the disposable administrator; Workload
// authorization and capacity selection remain explicit test fixtures.
func TestProviderDrainWorkloadRestrictedPostgres(t *testing.T) {
	if os.Getenv("CCP_PROVIDER_HTTP_CI") != "1" {
		t.Skip("requires disposable Provider HTTP PostgreSQL acceptance")
	}
	u, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/postgres" || u.User == nil || u.User.Username() != "postgres" {
		t.Fatal("expected disposable loopback PostgreSQL administrator")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	open := func(dsn, expectedRole string) *sql.DB {
		t.Helper()
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal("open disposable PostgreSQL failed")
		}
		t.Cleanup(func() { _ = db.Close() })
		var session, effective string
		if err := db.QueryRowContext(ctx, "SELECT session_user,current_user").Scan(&session, &effective); err != nil || session != expectedRole || effective != expectedRole {
			t.Fatalf("expected independent %s login", expectedRole)
		}
		return db
	}
	admin := open(u.String(), "postgres")
	suffix := providerManagementTestSuffix(t)
	login := func(prefix string, grants ...string) (*sql.DB, string) {
		t.Helper()
		role := prefix + suffix
		if err := pgtest.ExecCatalog(ctx, admin, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD 'provider-http-ci-only' NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS", role)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
			defer stop()
			if err := pgtest.CleanupRole(cleanup, admin, role); err != nil {
				t.Error(err)
			}
		})
		statements := []string{"GRANT USAGE ON SCHEMA public TO " + role}
		for _, grant := range grants {
			statements = append(statements, grant+" TO "+role)
		}
		if err := pgtest.ExecCatalog(ctx, admin, statements...); err != nil {
			t.Fatal(err)
		}
		v := *u
		v.User = url.UserPassword(role, "provider-http-ci-only")
		return open(v.String(), role), role
	}
	directory, _ := login("provider_dir_", "GRANT SELECT ON public.compute_service_identities,public.compute_service_project_grants")
	manager, managerRole := login("provider_mgr_", "GRANT SELECT,INSERT ON public.compute_providers", "GRANT UPDATE(state,version,last_reason_code,updated_at) ON public.compute_providers")
	workloads, _ := login("provider_work_", "GRANT SELECT ON public.compute_providers", "GRANT UPDATE(provider_id) ON public.compute_providers", // FOR SHARE; lifecycle trigger forbids identity mutation.
		"GRANT SELECT,INSERT ON public.compute_workloads,public.compute_allocations,public.compute_operations,public.compute_outbox_events", "GRANT UPDATE(latest_allocation_id,updated_at) ON public.compute_workloads")
	for _, check := range []struct {
		db *sql.DB
		q  string
	}{
		{directory, "SELECT * FROM public.compute_providers"},
		{manager, "SELECT * FROM public.compute_service_identities"},
		{manager, "SELECT * FROM public.compute_workloads"},
		{manager, "SELECT * FROM public.compute_provider_lifecycle_audit"},
		{workloads, "UPDATE public.compute_providers SET state='DRAINING' WHERE false"},
	} {
		_, err := check.db.ExecContext(ctx, check.q)
		var state interface{ SQLState() string }
		if !errors.As(err, &state) || state.SQLState() != "42501" {
			t.Fatalf("expected independent login boundary for %s, got %v", check.q, err)
		}
	}
	repo := func(db *sql.DB) *postgres.Repository {
		t.Helper()
		r, err := postgres.NewRepository(db)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	tenant, providerID := "tenant-provider-http-"+suffix, "provider-http-"+suffix
	adminSubject, workSubject := "spiffe://fixture/provider-admin-"+suffix, "spiffe://fixture/runtime-"+suffix
	if _, err := admin.ExecContext(ctx, `INSERT INTO public.compute_service_identities(spiffe_id,tenant_id,service_name) VALUES($1,$3,'compute-admin'),($2,$3,'agent-runtime')`, adminSubject, workSubject, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.ExecContext(ctx, `INSERT INTO public.compute_service_project_grants(spiffe_id,tenant_id,project_id,granted_by) VALUES($1,$2,'project-001','fixture')`, workSubject, tenant); err != nil {
		t.Fatal(err)
	}
	auth, err := NewSPIFFEWorkloadAuthenticator("fixture", repo(directory))
	if err != nil {
		t.Fatal(err)
	}
	var grants []ProviderManagementGrant
	for _, action := range []string{"register", "read", "drain"} {
		grants = append(grants, ProviderManagementGrant{Subject: adminSubject, TenantID: tenant, Service: "compute-admin", ProviderID: providerID, Action: action})
	}
	policy, err := NewExactProviderManagementAuthorizer(grants)
	if err != nil {
		t.Fatal(err)
	}
	manage, err := NewProviderManagementHandler(ProviderManagementDependencies{Authenticator: auth, Authorizer: policy, Repository: repo(manager)})
	if err != nil {
		t.Fatal(err)
	}
	selector := &providerDrainRaceSelector{selection: WorkloadProviderSelection{ProviderID: providerID, PoolID: "fixture-pool"}, selected: make(chan struct{}), resume: make(chan struct{})}
	defer func() {
		select {
		case <-selector.resume:
		default:
			close(selector.resume)
		}
	}()
	create, err := NewWorkloadCreateHandler(WorkloadCreateDependencies{Authenticator: auth, Authorizer: &testWorkloadAuthorizer{}, ProviderSelector: selector, Repository: repo(workloads)})
	if err != nil {
		t.Fatal(err)
	}
	manageServer, manageClient := newProviderManagementTLSTestClient(t, manage, adminSubject)
	createServer, createClient := newProviderManagementTLSTestClient(t, create, workSubject)
	// A legitimate workload identity still lacks management permission.
	deniedServer, deniedClient := newProviderManagementTLSTestClient(t, manage, workSubject)
	type result struct {
		status int
		body   []byte
		err    error
	}
	call := func(server string, client *http.Client, method, path, body, key string) result {
		req, err := http.NewRequestWithContext(ctx, method, server+path, strings.NewReader(body))
		if err != nil {
			return result{err: err}
		}
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		resp, err := client.Do(req)
		if err != nil {
			return result{err: err}
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, 8192))
		if err == nil && (resp.TLS == nil || resp.TLS.Version != tls.VersionTLS13 || resp.Header.Get("Cache-Control") != "no-store") {
			err = errors.New("expected TLS 1.3 and no-store")
		}
		return result{status: resp.StatusCode, body: b, err: err}
	}
	want := func(r result, status int) []byte {
		t.Helper()
		if r.err != nil || r.status != status {
			t.Fatalf("HTTP status=%d want=%d body=%s err=%v", r.status, status, r.body, r.err)
		}
		return r.body
	}
	registration := fmt.Sprintf(`{"provider_id":%q,"cluster_scope":"fixture-cluster","adapter_source":"kubernetes","adapter_version":"v1","capability_digest":"sha256:%s"}`, providerID, strings.Repeat("a", 64))
	path := providerManagementCollection + "/" + providerID
	drain := `{"expected_version":1,"reason_code":"MAINTENANCE"}`
	// The same selection is not eligible before authoritative registration.
	// Reuse its key after registration to prove the rejected attempt is atomic.
	unregistered := want(call(createServer.URL, createClient, http.MethodPost, "/api/v1/workloads", validCreateBody(), "first"), 503)
	var unknown workloadAPIError
	if err := json.Unmarshal(unregistered, &unknown); err != nil || unknown.Code != "NO_ELIGIBLE_PROVIDER" || strings.Contains(string(unregistered), providerID) {
		t.Fatalf("unsafe unregistered Provider response: %s", unregistered)
	}
	want(call(manageServer.URL, manageClient, http.MethodPost, providerManagementCollection, registration, ""), 201)
	want(call(deniedServer.URL, deniedClient, http.MethodPost, path+"/drain", drain, ""), 403)
	first := want(call(createServer.URL, createClient, http.MethodPost, "/api/v1/workloads", validCreateBody(), "first"), 202)
	var accepted workloadAcceptedResponse
	if err := json.Unmarshal(first, &accepted); err != nil || accepted.WorkloadID == "" || accepted.AllocationID == "" || accepted.ComputeOperationID == "" {
		t.Fatal("missing durable acceptance identity")
	}
	pending := make(chan result, 1)
	go func() {
		pending <- call(createServer.URL, createClient, http.MethodPost, "/api/v1/workloads", validCreateBody(), "in-flight")
	}()
	select {
	case <-selector.selected:
	case <-ctx.Done():
		t.Fatal("stale selection did not reach barrier")
	}
	want(call(manageServer.URL, manageClient, http.MethodPost, path+"/drain", drain, ""), 200)
	close(selector.resume)
	var failure []byte
	select {
	case r := <-pending:
		failure = want(r, 503)
	case <-ctx.Done():
		t.Fatal("in-flight acceptance did not finish")
	}
	var unavailable workloadAPIError
	if err := json.Unmarshal(failure, &unavailable); err != nil || unavailable.Code != "NO_ELIGIBLE_PROVIDER" || strings.Contains(string(failure), providerID) {
		t.Fatalf("unsafe Provider Drain response: %s", failure)
	}
	// A fresh request still using the stale selector must also fail; the
	// exact replay bypasses selection and retains the original identities.
	want(call(createServer.URL, createClient, http.MethodPost, "/api/v1/workloads", validCreateBody(), "later"), 503)
	replayed := want(call(createServer.URL, createClient, http.MethodPost, "/api/v1/workloads", validCreateBody(), "first"), 202)
	if string(replayed) != string(first) || selector.calls.Load() != 4 {
		t.Fatal("exact Workload replay changed its response or invoked selection")
	}
	want(call(createServer.URL, createClient, http.MethodPost, "/api/v1/workloads", strings.Replace(validCreateBody(), "run-001", "run-other", 1), "first"), 409)
	want(call(manageServer.URL, manageClient, http.MethodPost, path+"/drain", drain, ""), 409)
	replayProvider := want(call(manageServer.URL, manageClient, http.MethodPost, providerManagementCollection, registration, ""), 200)
	var p providerManagementResponse
	if err := json.Unmarshal(replayProvider, &p); err != nil || p.State != "DRAINING" || p.Version != 2 {
		t.Fatal("Provider registration replay resurrected Drain")
	}
	var workCount, allocCount, opCount, eventCount int
	if err := admin.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM public.compute_workloads WHERE tenant_id=$1),
		(SELECT count(*) FROM public.compute_allocations WHERE tenant_id=$1),
		(SELECT count(*) FROM public.compute_operations WHERE tenant_id=$1),
		(SELECT count(*) FROM public.compute_outbox_events WHERE tenant_id=$1)`, tenant).Scan(&workCount, &allocCount, &opCount, &eventCount); err != nil || workCount != 1 || allocCount != 1 || opCount != 1 || eventCount != 2 {
		t.Fatalf("unexpected durable rows %d/%d/%d/%d err=%v", workCount, allocCount, opCount, eventCount, err)
	}
	var auditCount, exactEvents int
	if err := admin.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE actor_db_role=$2 AND ((version=1 AND state='REGISTERED' AND previous_state IS NULL) OR (version=2 AND state='DRAINING' AND previous_state='REGISTERED' AND reason_code='MAINTENANCE'))) FROM public.compute_provider_lifecycle_audit WHERE provider_id=$1`, providerID, managerRole).Scan(&auditCount, &exactEvents); err != nil || auditCount != 2 || exactEvents != 2 {
		t.Fatalf("unexpected durable Provider audit %d/%d err=%v", auditCount, exactEvents, err)
	}
	t.Log("provider_drain_http=PASS mtls=1.3 postgres=real logins=separate unregistered=503 retry_registered=202 stale_selection=503 new_acceptance=denied replay=stable writes=1/1/1/2 audit=2 workload_policy=fixture physical_gpu=false")
}

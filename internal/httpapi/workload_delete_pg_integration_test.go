package httpapi

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/pgtest"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// The authorizer and provider evidence below are fixtures, not production policy
// or physical resource evidence.
type deleteFixturePolicy struct {
	allow atomic.Bool
}

func (a *deleteFixturePolicy) AuthorizeDelete(_ context.Context, _ WorkloadPrincipal, request WorkloadDeleteRequest, digest string) error {
	expected, err := deleteRequestDigest(request)
	if !a.allow.Load() || err != nil || digest != expected ||
		request.ProjectID != "project-001" || request.OwnerRef.ResourceID != "run-001" ||
		request.Kind != operation.Delete || request.DesiredGeneration != 2 ||
		request.Authorization == nil || request.Authorization.GuardOperationID != "guard-001" {
		return errors.New("fixture policy denied")
	}
	return nil
}

// deleteFixtureListPolicy is independent of the directory grant and is not a
// production policy authority.
type deleteFixtureListPolicy struct {
	tenant string
	allow  atomic.Bool
}

func (a *deleteFixtureListPolicy) AuthorizeListProjects(_ context.Context, p WorkloadPrincipal) ([]string, error) {
	if !a.allow.Load() || p.TenantID != a.tenant || !projectAllowed(p, "project-001") {
		return nil, errors.New("fixture list policy denied")
	}
	return []string{"project-001"}, nil
}

func (a *deleteFixtureListPolicy) AuthorizeListItem(_ context.Context, p WorkloadPrincipal, item postgres.WorkloadListItem) error {
	if !a.allow.Load() || p.TenantID != a.tenant || item.TenantID != a.tenant || item.ProjectID != "project-001" {
		return errors.New("fixture list item denied")
	}
	return nil
}

func TestWorkloadDeleteRestrictedPostgres(t *testing.T) {
	if os.Getenv("CCP_PROVIDER_HTTP_CI") != "1" {
		t.Skip("requires disposable Workload DELETE HTTP PostgreSQL acceptance")
	}
	u, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/postgres" || u.User == nil || u.User.Username() != "postgres" {
		t.Fatal("expected disposable loopback PostgreSQL administrator")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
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
	directory, directoryRole := login("delete_dir_", "GRANT SELECT ON public.compute_service_identities,public.compute_service_project_grants")
	workloads, workloadRole := login("delete_work_", "GRANT SELECT ON public.compute_providers", "GRANT UPDATE(provider_id) ON public.compute_providers",
		"GRANT SELECT,INSERT ON public.compute_workloads,public.compute_allocations,public.compute_operations,public.compute_outbox_events",
		"GRANT UPDATE(latest_allocation_id,desired_generation,desired_state,observed_phase,version,updated_at) ON public.compute_workloads",
		"GRANT UPDATE(phase,version,updated_at) ON public.compute_allocations",
		"GRANT UPDATE(updated_at) ON public.compute_operations") // FOR SHARE on the source CREATE.
	listReader, _ := login("list_read_", "GRANT SELECT ON public.compute_workloads")
	for _, check := range []struct {
		db *sql.DB
		q  string
	}{
		{directory, "SELECT * FROM public.compute_workloads"},
		{listReader, "SELECT * FROM public.compute_service_identities"},
		{listReader, "UPDATE public.compute_workloads SET version=version WHERE false"},
		{listReader, "DELETE FROM public.compute_workloads WHERE false"},
		{workloads, "SELECT * FROM public.compute_service_identities"},
		{workloads, "UPDATE public.compute_operations SET status='SUCCEEDED' WHERE false"},
		{workloads, "UPDATE public.compute_outbox_events SET payload='{}' WHERE false"},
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
	tenant, providerID := "tenant-delete-http-"+suffix, "provider-delete-http-"+suffix
	subject, foreign := "spiffe://fixture/runtime-"+suffix, "spiffe://fixture/foreign-"+suffix
	if _, err := admin.ExecContext(ctx, `INSERT INTO public.compute_service_identities(spiffe_id,tenant_id,service_name) VALUES($1,$3,'agent-runtime'),($2,$4,'agent-runtime')`, subject, foreign, tenant, tenant+"-foreign"); err != nil {
		t.Fatal(err)
	}
	grantProject := func() {
		t.Helper()
		if _, err := admin.ExecContext(ctx, `INSERT INTO public.compute_service_project_grants(spiffe_id,tenant_id,project_id,granted_by) VALUES($1,$2,'project-001','fixture')`, subject, tenant); err != nil {
			t.Fatal(err)
		}
	}
	grantProject()
	adminRepo := repo(admin)
	if _, _, err := adminRepo.RegisterProvider(ctx, postgres.ProviderRegistration{
		ProviderID: providerID, ClusterScope: "fixture-cluster", AdapterSource: "kubernetes",
		AdapterVersion: "v1", CapabilityDigest: "sha256:" + strings.Repeat("a", 64),
	}); err != nil {
		t.Fatal(err)
	}
	ca := p03NewTestCA(t, "workload PostgreSQL fixture CA")
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	cert, key, _ := ca.leaf(t, "", true)
	var policy *deleteFixturePolicy
	listPolicy := &deleteFixtureListPolicy{tenant: tenant}
	listPolicy.allow.Store(true)
	// Fixed test-only key; production must supply a dedicated random key.
	listKey := []byte(strings.Repeat("l", 32))
	var ready *atomic.Bool
	var serverURL string
	var stopService func()
	var selector *testProviderSelector
	startService := func() {
		t.Helper()
		ready = &atomic.Bool{}
		policy = &deleteFixturePolicy{}
		policy.allow.Store(true)
		selector = &testProviderSelector{selection: WorkloadProviderSelection{ProviderID: providerID, PoolID: "fixture-pool"}}
		appRepo := repo(workloads)
		deps := WorkloadMTLSDependencies{
			IdentityResolver: repo(directory),
			Create: WorkloadCreateDependencies{Authorizer: &testWorkloadAuthorizer{},
				ProviderSelector: selector, Repository: appRepo},
			Read:   WorkloadReadDependencies{Authorizer: &testWorkloadReadAuthorizer{}, Repository: appRepo},
			Delete: WorkloadDeleteDependencies{Authorizer: policy, Repository: appRepo},
			List:   &WorkloadListDependencies{Authorizer: listPolicy, Repository: repo(listReader), CursorKey: listKey},
		}
		opts := WorkloadMTLSOptions{CertificatePEM: cert, PrivateKeyPEM: key, ClientRoots: roots, TrustDomain: "fixture"}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		serviceCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		serviceReady := ready
		go func() { done <- ServeWorkloadMTLS(serviceCtx, listener, serviceReady, deps, opts) }()
		stopped := false
		stopService = func() {
			t.Helper()
			if stopped {
				return
			}
			stopped = true
			stop()
			select {
			case err := <-done:
				if err != nil || serviceReady.Load() {
					t.Errorf("workload service shutdown: %v ready=%v", err, serviceReady.Load())
				}
			case <-time.After(16 * time.Second):
				t.Error("workload service did not stop")
			}
		}
		t.Cleanup(stopService)
		serverURL = "https://" + listener.Addr().String()
	}
	reconnect := func(role string) *sql.DB {
		t.Helper()
		v := *u
		v.User = url.UserPassword(role, "provider-http-ci-only")
		return open(v.String(), role)
	}
	restartService := func() {
		t.Helper()
		stopService()
		if err := errors.Join(directory.Close(), workloads.Close()); err != nil {
			t.Fatal(err)
		}
		directory, workloads = reconnect(directoryRole), reconnect(workloadRole)
		startService()
	}
	startService()
	clientFor := func(subject string) *http.Client {
		t.Helper()
		_, _, leaf := ca.leaf(t, subject, false)
		transport := &http.Transport{TLSClientConfig: &tls.Config{
			RootCAs: roots, MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{leaf},
		}, DisableKeepAlives: true}
		t.Cleanup(transport.CloseIdleConnections)
		return &http.Client{Transport: transport, Timeout: 5 * time.Second}
	}
	client, foreignClient := clientFor(subject), clientFor(foreign)
	unknownClient := clientFor("spiffe://fixture/unknown-" + suffix)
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
	want(call(serverURL, client, http.MethodPost, "/api/v1/workloads", validCreateBody(), "first"), 503)
	ready.Store(true)
	want(call(serverURL, unknownClient, http.MethodPost, "/api/v1/workloads", validCreateBody(), "first"), 401)
	first := want(call(serverURL, client, http.MethodPost, "/api/v1/workloads", validCreateBody(), "first"), 202)
	// Recreate the listener, server, resolver, repository and independent DB
	// sessions. Replays must not consult a new Provider selection.
	restartService()
	want(call(serverURL, client, http.MethodPost, "/api/v1/workloads", validCreateBody(), "first"), 503)
	ready.Store(true)
	createdAgain := want(call(serverURL, client, http.MethodPost, "/api/v1/workloads", validCreateBody(), "first"), 202)
	if selector.calls != 0 {
		t.Fatal("CREATE replay consulted Provider selection after service restart")
	}
	if string(createdAgain) != string(first) {
		t.Fatal("CREATE replay changed receipt")
	}
	var accepted workloadAcceptedResponse
	if err := json.Unmarshal(first, &accepted); err != nil || accepted.WorkloadID == "" || accepted.ComputeOperationID == "" || accepted.AllocationID == "" {
		t.Fatal("missing durable CREATE acceptance")
	}
	// Exercise actual collection GET over the existing TLS 1.3 listener, using
	// the separate SELECT-only repository, not a fake list repository.
	collection := "/api/v1/workloads"
	want(call(serverURL, unknownClient, http.MethodGet, collection, "", ""), 401)
	want(call(serverURL, foreignClient, http.MethodGet, collection, "", ""), 403)
	listPolicy.allow.Store(false)
	want(call(serverURL, client, http.MethodGet, collection, "", ""), 403)
	listPolicy.allow.Store(true)
	want(call(serverURL, client, http.MethodGet, collection+"?cursor=invalid", "", ""), 400)
	type listPage struct {
		Items []workloadListItemResponse `json:"items"`
		Next  *string                    `json:"next_cursor"`
	}
	readPage := func(query string) listPage {
		t.Helper()
		raw := want(call(serverURL, client, http.MethodGet, collection+query, "", ""), 200)
		var page listPage
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatalf("invalid Workload list response: %v", err)
		}
		return page
	}
	// A temporary older row gives the live HTTP cursor a second page without
	// adding another CREATE operation or changing the DELETE fixture's counts.
	olderID := "list-older-" + suffix
	if _, err := admin.ExecContext(ctx, `INSERT INTO public.compute_workloads
 (workload_id,tenant_id,project_id,owner_service,owner_resource_type,owner_resource_id,normalized_request,request_digest,idempotency_key,desired_state,observed_phase,created_at,updated_at)
 SELECT $1,tenant_id,project_id,owner_service,owner_resource_type,owner_resource_id,normalized_request,request_digest,$1,desired_state,observed_phase,created_at-interval '1 second',updated_at
 FROM public.compute_workloads WHERE tenant_id=$2 AND workload_id=$3`, olderID, tenant, accepted.WorkloadID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := admin.ExecContext(cleanup, "DELETE FROM public.compute_workloads WHERE tenant_id=$1 AND workload_id=$2", tenant, olderID); err != nil {
			t.Error(err)
		}
	})
	page := readPage("?limit=1")
	if len(page.Items) != 1 || page.Items[0].WorkloadID != accepted.WorkloadID || page.Items[0].ProjectID != "project-001" || page.Next == nil || *page.Next == "" {
		t.Fatalf("unexpected first Workload list page: %+v", page)
	}
	cursorQuery := "?limit=1&cursor=" + url.QueryEscape(*page.Next)
	second := readPage(cursorQuery)
	if len(second.Items) != 1 || second.Items[0].WorkloadID != olderID || second.Items[0].LatestAllocationID != nil || second.Next != nil {
		t.Fatalf("unexpected second Workload list page: %+v", second)
	}
	listPolicy.allow.Store(false)
	want(call(serverURL, client, http.MethodGet, collection+cursorQuery, "", ""), 403)
	listPolicy.allow.Store(true)
	if _, err := admin.ExecContext(ctx, "DELETE FROM public.compute_workloads WHERE tenant_id=$1 AND workload_id=$2", tenant, olderID); err != nil {
		t.Fatal(err)
	}
	path, body := "/api/v1/workloads/"+accepted.WorkloadID, deletePermitBody("fixture-delete-permit")
	want(call(serverURL, client, http.MethodDelete, path, body, "delete"), 409)
	want(call(serverURL, foreignClient, http.MethodGet, path, "", ""), 404)
	want(call(serverURL, foreignClient, http.MethodDelete, path, body, "delete"), 404)

	// Simulated provider inspection is recorded through the real journal and
	// lease/fence transaction. No GPU or release evidence is asserted.
	o, err := adminRepo.GetOperation(ctx, tenant, accepted.ComputeOperationID)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := adminRepo.ClaimOperation(ctx, tenant, o.ID, o.Version, "fixture-worker", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	started, err := adminRepo.StartOperation(ctx, tenant, o.ID, claimed.Version, "fixture-worker", claimed.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	unknown, err := adminRepo.MarkOperationUnknown(ctx, tenant, o.ID, started.Version, "fixture-worker", started.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	restartService()
	ready.Store(true)
	state := want(call(serverURL, client, http.MethodGet, path, "", ""), 200)
	var pending workloadReadResponse
	if err := json.Unmarshal(state, &pending); err != nil || len(pending.Operations) != 1 ||
		pending.Operations[0].OperationID != unknown.ID || pending.Operations[0].Status != operation.Unknown {
		t.Fatalf("UNKNOWN not retained across service restart: %s", state)
	}
	want(call(serverURL, client, http.MethodDelete, path, body, "delete"), 409)
	reconciling, err := adminRepo.BeginOperationReconciliation(ctx, tenant, o.ID, unknown.Version, "", 0, "fixture-reconciler", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var observedAt time.Time
	if err := admin.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&observedAt); err != nil {
		t.Fatal(err)
	}
	resourceID, resourceUID := "fixture/job-"+suffix, "uid-"+suffix
	obs := operation.Observation{
		OperationID: o.ID, TenantID: tenant, WorkloadID: o.WorkloadID, ProviderID: o.ProviderID, DesiredGeneration: o.Generation,
		Result: operation.ResourcePresent, ResourceID: resourceID, ResourceUID: resourceUID,
		ResourceOperationID: o.ID, ResourceGeneration: o.Generation, ResourceVersion: "fixture-rv", ObservedAt: observedAt,
	}
	create, err := adminRepo.ReconcileOperation(ctx, tenant, o.ID, reconciling.Version, "fixture-reconciler", reconciling.FenceToken, postgres.InspectionEvidence{
		ObservationID: "obs-delete-http-" + suffix, EventID: "event-delete-http-" + suffix,
		CorrelationID: "corr-delete-http-" + suffix, Source: "fixture-provider", AdapterVersion: "v1", Observation: obs,
	})
	if err != nil || create.Status != operation.Succeeded {
		t.Fatalf("fixture CREATE reconcile: %v", err)
	}
	if _, err := adminRepo.BeginProviderDrain(ctx, providerID, 1, "MAINTENANCE"); err != nil {
		t.Fatal(err)
	}
	policy.allow.Store(false)
	want(call(serverURL, client, http.MethodDelete, path, body, "delete"), 403)
	policy.allow.Store(true)
	deleted := want(call(serverURL, client, http.MethodDelete, path, body, "delete"), 202)
	var receipt workloadDeleteAcceptedResponse
	if err := json.Unmarshal(deleted, &receipt); err != nil || receipt.DesiredGeneration != 2 || receipt.DesiredState != "DELETE_REQUESTED" || receipt.WorkloadID != accepted.WorkloadID || receipt.StatusURL != path || receipt.ComputeOperationID == "" {
		t.Fatalf("bad DELETE receipt: %s", deleted)
	}
	restartService()
	want(call(serverURL, client, http.MethodDelete, path, body, "delete"), 503)
	ready.Store(true)
	policy.allow.Store(false)
	want(call(serverURL, client, http.MethodDelete, path, body, "delete"), 403)
	policy.allow.Store(true)
	if _, err := admin.ExecContext(ctx, `DELETE FROM public.compute_service_project_grants WHERE spiffe_id=$1 AND tenant_id=$2 AND project_id='project-001'`, subject, tenant); err != nil {
		t.Fatal(err)
	}
	want(call(serverURL, client, http.MethodDelete, path, body, "delete"), 404)
	want(call(serverURL, client, http.MethodGet, collection+cursorQuery, "", ""), 403)
	grantProject()
	restored := readPage("")
	if len(restored.Items) != 1 || restored.Items[0].WorkloadID != accepted.WorkloadID || restored.Next != nil {
		t.Fatalf("unexpected restored Workload list: %+v", restored)
	}
	replay := want(call(serverURL, client, http.MethodDelete, path, deletePermitBody("refreshed-fixture-permit"), "delete"), 202)
	if string(replay) != string(deleted) {
		t.Fatal("replay changed receipt")
	}
	want(call(serverURL, client, http.MethodDelete, path, body, "different-key"), 409)
	read := want(call(serverURL, client, http.MethodGet, path, "", ""), 200)
	var details workloadReadResponse
	if err := json.Unmarshal(read, &details); err != nil || details.Workload.DesiredState != "DELETE_REQUESTED" || details.Workload.ObservedPhase != "RELEASING" ||
		details.Workload.DesiredGeneration != 2 || len(details.Allocations) != 1 || details.Allocations[0].Phase != "RELEASING" || details.Allocations[0].DesiredGeneration != 1 {
		t.Fatalf("unexpected release projection: %s", read)
	}
	remove, err := adminRepo.GetOperation(ctx, tenant, receipt.ComputeOperationID)
	if err != nil || remove.Kind != operation.Delete || remove.Status != operation.Pending || remove.Generation != 2 ||
		remove.ProviderID != providerID || remove.AllocationID != "" || remove.TargetResourceID != resourceID || remove.TargetResourceUID != resourceUID {
		t.Fatalf("incorrect durable DELETE target: %v", err)
	}
	// Read the first caller only from protected internal persistence, not the
	// returned HTTP payload or the current TLS connection.
	var deleteEvent string
	if err := admin.QueryRowContext(ctx, `SELECT event_id FROM public.compute_outbox_events WHERE tenant_id=$1 AND aggregate_id=$2 AND event_type='compute.operation.pending.v1'`, tenant, receipt.ComputeOperationID).Scan(&deleteEvent); err != nil {
		t.Fatal(err)
	}
	caller, err := adminRepo.ReadAcceptedCallerCandidate(ctx, tenant, deleteEvent, operation.Delete)
	if err != nil || caller.Subject != subject {
		t.Fatalf("DELETE persisted first caller: %+v %v", caller, err)
	}
	if caller.RequestDigest == remove.RequestDigest || strings.Contains(string(deleted), subject) || strings.Contains(string(replay), subject) {
		t.Fatal("wrong digest domain or provenance exposed in HTTP")
	}
	var creates, workloadCount, allocationCount int
	if err := admin.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM public.compute_operations WHERE tenant_id=$1 AND operation_kind='CREATE'),
		(SELECT count(*) FROM public.compute_workloads WHERE tenant_id=$1),
		(SELECT count(*) FROM public.compute_allocations WHERE tenant_id=$1)`, tenant).Scan(&creates, &workloadCount, &allocationCount); err != nil || creates != 1 || workloadCount != 1 || allocationCount != 1 {
		t.Fatalf("duplicate durable acceptance: %d/%d/%d err=%v", creates, workloadCount, allocationCount, err)
	}
	var deletes, events, leaked int
	if err := admin.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM public.compute_operations WHERE tenant_id=$1 AND operation_kind='DELETE'),
		(SELECT count(*) FROM public.compute_outbox_events WHERE tenant_id=$1 AND payload->>'operation_id'=$2),
		(SELECT count(*) FROM public.compute_outbox_events WHERE tenant_id=$1 AND (payload::text LIKE '%fixture-delete-permit%' OR payload::text LIKE '%refreshed-fixture-permit%'))`,
		tenant, remove.ID).Scan(&deletes, &events, &leaked); err != nil || deletes != 1 || events != 2 || leaked != 0 {
		t.Fatalf("unexpected writes or proof leakage: %d/%d/%d err=%v", deletes, events, leaked, err)
	}
	t.Log("workload_list_http_pg=PASS mtls=1.3 postgres=real select_only=true keyset_pages=2 foreign=403 unknown=401 policy=403 revoked=403 restored=200 guard=fixture")
	t.Log("workload_delete_http=PASS mtls=1.3 postgres=real logins=separate unresolved=409 foreign=404 policy=403 revoked=404 replay=stable writes=1/2 allocation=RELEASING guard=fixture provider=fixture physical_gpu=false entry=explicit-ServeTLS create_replay=stable readiness=503 unknown=401 service_restarts=3 fresh_db_logins=true unknown_persisted=true create_rows=1/1/1")
}

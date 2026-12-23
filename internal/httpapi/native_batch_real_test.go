package httpapi

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/identity"
	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/recovery"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// Explicitly isolated mTLS -> PostgreSQL acceptance -> native dispatcher ->
// Kubernetes API -> inspect-only journal recovery. No nodes or controllers,
// no actual user tasks, production credentials or Agent Permit.
func TestNativeBatchRealMTLSLifecycle(t *testing.T) {
	dsn := os.Getenv("CCP_PREVIEW_CI_DSN")
	if dsn == "" || os.Getenv("CCP_BATCH_WRITER_TOKEN") == "" {
		t.Skip("requires disposable integration harness")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ccp_preview_ci" || u.User == nil || u.User.Username() != "agent" {
		t.Fatal("expected disposable DB")
	}
	api, err := url.Parse(os.Getenv("CCP_REAL_ROUTE_API"))
	if err != nil || api.Hostname() != "127.0.0.1" || api.Scheme != "https" {
		t.Fatal("expected disposable API")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo, err := postgres.NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	const tenant = "native-batch-ci"
	const project = "native-project"
	const subject = "spiffe://cluster.local/ns/compute-control-panel/sa/native-operator"
	const other = "spiffe://cluster.local/ns/compute-control-panel/sa/other"
	const agent = "spiffe://cluster.local/ns/agent-runtime/sa/agent"
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []string{subject, other, agent} {
		service := identity.NativeBatchService
		if s == agent {
			service = "agent-runtime"
		}
		exec(`INSERT INTO public.compute_service_identities(spiffe_id,tenant_id,service_name) VALUES($1,$2,$3)`, s, tenant, service)
		exec(`INSERT INTO public.compute_service_project_grants(spiffe_id,tenant_id,project_id,granted_by) VALUES($1,$2,$3,'test-admin')`, s, tenant, project)
	}
	class := provider.JobPreviewPolicy{TenantID: tenant, ProjectID: project, PoolID: "native-pool", ProviderID: "native-provider", Image: os.Getenv("CCP_PREVIEW_IMAGE"), ClassID: "cpu-batch", ClassRevision: "v1", ServiceAccount: "batch-preview", MaxCPUMilli: 1000, MaxMemoryBytes: 512 << 20, MaxDurationSeconds: 120,
		Route: provider.KueueQueueRoutePin{ClusterNamespaceUID: os.Getenv("CCP_REAL_ROUTE_ANCHOR"), Namespace: "ccp-route-test", NamespaceUID: os.Getenv("CCP_REAL_ROUTE_NS"), LocalQueueName: "ccp-route-lq", LocalQueueUID: os.Getenv("CCP_REAL_ROUTE_LQ"), ClusterQueueName: "ccp-route-cq", ClusterQueueUID: os.Getenv("CCP_REAL_ROUTE_CQ"), FlavorName: "ccp-route-flavor", FlavorUID: os.Getenv("CCP_REAL_ROUTE_FLAVOR")}}
	digest, err := provider.BoundedBatchCapabilityDigest(class)
	if err != nil {
		t.Fatal(err)
	}
	g := identity.NativeBatchGrant{Subject: subject, TenantID: tenant, ProjectID: project, ProviderID: class.ProviderID, PoolID: class.PoolID, CapabilityDigest: digest}
	if _, created, err := repo.RegisterProvider(ctx, postgres.ProviderRegistration{ProviderID: class.ProviderID, ClusterScope: "disposable-envtest", AdapterSource: "kueue-bounded-native", AdapterVersion: "v1", CapabilityDigest: digest}); err != nil || !created {
		t.Fatalf("register %v %v", created, err)
	}
	// Exercise claim/start, HTTP acceptance and reconciliation using a
	// separate non-superuser application login. The minimal metadata-only
	// UPDATE columns permit PostgreSQL row locks, not changing grants/status.
	adminRepo := repo
	login := func(role string, grants ...string) *sql.DB {
		t.Helper()
		exec("CREATE ROLE " + role + " LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS")
		exec("GRANT USAGE ON SCHEMA public TO " + role)
		for _, grant := range grants {
			exec(grant + " TO " + role)
		}
		v := *u
		v.User = url.User(role)
		db, err := sql.Open("pgx", v.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		var got string
		if err := db.QueryRowContext(ctx, "SELECT session_user").Scan(&got); err != nil || got != role {
			t.Fatalf("login %s %v", got, err)
		}
		return db
	}
	app := login("ccp_native_app_ci",
		"GRANT SELECT ON public.compute_providers,public.compute_service_identities,public.compute_service_project_grants",
		"GRANT UPDATE(updated_at) ON public.compute_providers,public.compute_service_identities,public.compute_service_project_grants",
		"GRANT SELECT,INSERT ON public.compute_workloads,public.compute_allocations,public.compute_operations,public.compute_outbox_events,public.compute_resource_observations",
		"GRANT UPDATE(latest_allocation_id,desired_generation,desired_state,observed_phase,version,updated_at) ON public.compute_workloads",
		"GRANT UPDATE(phase,version,updated_at) ON public.compute_allocations",
		"GRANT UPDATE(version,fence_token,status,lease_owner,lease_expires_at,provider_resource_id,provider_resource_uid,error_code,manual_review_code,cleanup_required,reconcile_required,updated_at) ON public.compute_operations",
		"GRANT UPDATE(next_attempt_at) ON public.compute_outbox_events")
	dir := login("ccp_native_directory_ci", "GRANT SELECT ON public.compute_service_identities,public.compute_service_project_grants")
	for _, probe := range []struct {
		db *sql.DB
		q  string
	}{
		{app, "UPDATE public.compute_service_project_grants SET status='ACTIVE' WHERE false"},
		{app, "UPDATE public.compute_service_identities SET service_name='compute-control-panel' WHERE false"},
		{app, "UPDATE public.compute_providers SET state='REGISTERED' WHERE false"},
		{app, "UPDATE public.compute_outbox_events SET payload='{}' WHERE false"},
		{dir, "SELECT * FROM public.compute_workloads"},
		{dir, "UPDATE public.compute_service_project_grants SET status='ACTIVE' WHERE false"},
	} {
		_, err := probe.db.ExecContext(ctx, probe.q)
		var state interface{ SQLState() string }
		if !errors.As(err, &state) || state.SQLState() != "42501" {
			t.Fatalf("test role exceeded authority: %s %v", probe.q, err)
		}
	}
	repo, err = postgres.NewRepository(app)
	if err != nil {
		t.Fatal(err)
	}
	directoryRepo, err := postgres.NewRepository(dir)
	if err != nil {
		t.Fatal(err)
	}
	route, err := provider.NewServiceAccountKueueV1Beta2QueueCandidate(api.String(), os.Getenv("CCP_REAL_ROUTE_CA"), os.Getenv("CCP_REAL_ROUTE_TOKEN"))
	if err != nil {
		t.Fatal(err)
	}
	// A scoped binding DB account is independent from the journal repository.
	newDispatcher := func() (*recovery.NativeBatchDispatcher, *sql.DB) {
		t.Helper()
		binding, bdb, err := provider.OpenDurablePostgresKueueJobBindingStore(ctx, os.Getenv("CCP_BATCH_BINDING_DSN"))
		if err != nil {
			t.Fatal(err)
		}
		d, err := recovery.NewNativeBatchDispatcher(repo, g, class, route, api.String(), os.Getenv("CCP_REAL_ROUTE_CA"), os.Getenv("CCP_BATCH_WRITER_TOKEN"), binding)
		if err != nil {
			bdb.Close()
			t.Fatal(err)
		}
		return d, bdb
	}
	deps, err := NativeBatchWorkloadDependencies(g, class, repo, directoryRepo)
	if err != nil {
		t.Fatal(err)
	}
	ca := p03NewTestCA(t, "native-batch-test")
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	cert, key, _ := ca.leaf(t, "", true)
	var ready atomic.Bool
	ready.Store(true)
	srv, err := NewWorkloadMTLSServer(&ready, deps, WorkloadMTLSOptions{CertificatePEM: cert, PrivateKeyPEM: key, ClientRoots: roots, TrustDomain: "cluster.local"})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.ServeTLS(ln, "", "") }()
	defer func() {
		srv.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("server %v", err)
		}
	}()
	clients := map[string]*http.Client{}
	for _, s := range []string{subject, other, agent} {
		_, _, c := ca.leaf(t, s, false)
		tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{c}}, DisableKeepAlives: true}
		defer tr.CloseIdleConnections()
		clients[s] = &http.Client{Transport: tr, Timeout: 10 * time.Second}
	}
	call := func(who, method, path, key, body string, want int) []byte {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, method, "https://"+ln.Addr().String()+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if key != "" {
			r.Header.Set("Idempotency-Key", key)
		}
		resp, err := clients[who].Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("%s %s status %d want %d: %s %v", who, method, resp.StatusCode, want, raw, err)
		}
		return raw
	}
	const body = `{"api_version":"compute.platform/v1","project_id":"native-project","owner_ref":{"service":"compute-control-panel","resource_type":"batch-task","resource_id":"task-1"},"resources":{"cpu":"0.125","memory":"128Mi"}}`
	path := "/api/v1/workloads"
	call(agent, "POST", path, "wrong-agent", body, 403)
	agentBody := strings.Replace(strings.Replace(body, "compute-control-panel", "agent-runtime", 1), "batch-task", "run", 1)
	call(agent, "POST", path, "wrong-agent-run", agentBody, 403)
	call(other, "POST", path, "wrong-native", body, 403)
	call(subject, "POST", path, "too-much", strings.Replace(body, "0.125", "2", 1), 403)
	raw := call(subject, "POST", path, "task-key", body, 202)
	var accept workloadAcceptedResponse
	if json.Unmarshal(raw, &accept) != nil || accept.ComputeOperationID == "" {
		t.Fatal("acceptance")
	}
	if got := call(subject, "POST", path, "task-key", body, 202); string(got) != string(raw) {
		t.Fatal("replay differs")
	}
	call(other, "POST", path, "task-key", body, 403)
	event := func(id string) string {
		t.Helper()
		var v string
		if err := db.QueryRowContext(ctx, `SELECT event_id FROM public.compute_outbox_events WHERE tenant_id=$1 AND aggregate_id=$2 AND aggregate_type='compute_operation' AND event_type='compute.operation.pending.v1'`, tenant, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	grant := func(status string) {
		exec(`UPDATE public.compute_service_project_grants SET status=$1 WHERE spiffe_id=$2 AND project_id=$3`, status, subject, project)
	}
	createEvent := event(accept.ComputeOperationID)
	// Existing Agent-originated acceptance cannot be laundered through the
	// native dispatcher even if a provider and project happen to match.
	_, norm, agentDigest, err := postgres.DecodeWorkloadCreate([]byte(agentBody))
	if err != nil {
		t.Fatal(err)
	}
	agentOpDigest, err := postgres.CreateOperationIntentDigest(agentDigest)
	if err != nil {
		t.Fatal(err)
	}
	agentFixture := postgres.AcceptWorkloadParams{Caller: postgres.AcceptedCaller{Subject: agent, RequestDigest: agentDigest},
		Workload:     postgres.CreateWorkloadParams{WorkloadID: "native-denial-agent-workload", TenantID: tenant, ProjectID: project, OwnerService: "agent-runtime", OwnerResourceType: "run", OwnerResourceID: "task-1", NormalizedRequest: norm, RequestDigest: agentDigest, IdempotencyKey: "native-denial-agent-key", EventID: "native-denial-agent-accepted", CorrelationID: "native-denial-agent-correlation"},
		AllocationID: "native-denial-agent-allocation", ProviderID: class.ProviderID, PoolID: class.PoolID, OperationEventID: "native-denial-agent-operation-event",
		Operation: operation.Operation{ID: "native-denial-agent-op", TenantID: tenant, WorkloadID: "native-denial-agent-workload", AllocationID: "native-denial-agent-allocation", ProviderID: class.ProviderID, IdempotencyKey: postgres.CreateOperationIdempotencyKey(tenant, "native-denial-agent-key"), RequestDigest: agentOpDigest, Generation: 1, Version: 1, Kind: operation.Create, Status: operation.Pending}}
	if _, created, err := repo.AcceptWorkload(ctx, agentFixture); err != nil || !created {
		t.Fatalf("seed isolated protected event %t %v", created, err)
	}
	// The installed native sweep never returns protected Agent events in the
	// same tenant/project/provider, and keyset continuation does not repeat
	// the just-seen event.
	items, err := repo.ListNativeBatchWakeups(ctx, g, "", 1)
	if err != nil || len(items) != 1 || items[0].EventID != createEvent || items[0].Kind != operation.Create || items[0].Status != operation.Pending {
		t.Fatalf("native sweep leaked/omitted work: %+v %v", items, err)
	}
	items, err = repo.ListNativeBatchWakeups(ctx, g, createEvent, 1)
	if err != nil || len(items) != 0 {
		t.Fatalf("native sweep cursor or protected event: %+v %v", items, err)
	}
	d, bdb := newDispatcher()
	defer bdb.Close()
	if _, err := d.Dispatch(ctx, agentFixture.OperationEventID, operation.Create, "native-worker", time.Minute); !errors.Is(err, identity.ErrNativeBatchDenied) {
		t.Fatalf("protected event laundered through native dispatch: %v", err)
	}
	agentCurrent, err := repo.GetOperation(ctx, tenant, agentFixture.Operation.ID)
	if err != nil || agentCurrent.Status != operation.Pending || agentCurrent.Version != 1 {
		t.Fatalf("protected operation changed %+v %v", agentCurrent, err)
	}
	grant("REVOKED")
	call(subject, "GET", path+"/"+accept.WorkloadID, "", "", 404)
	if _, err := d.Dispatch(ctx, createEvent, operation.Create, "native-worker", time.Minute); !errors.Is(err, identity.ErrNativeBatchDenied) {
		t.Fatalf("revoked dispatch %v", err)
	}
	op, err := repo.GetOperation(ctx, tenant, accept.ComputeOperationID)
	if err != nil || op.Status != operation.Pending || op.Version != 1 {
		t.Fatalf("denied mutation %+v %v", op, err)
	}
	grant("ACTIVE")
	call(subject, "GET", path+"/"+accept.WorkloadID, "", "", 200)
	call(other, "GET", path+"/"+accept.WorkloadID, "", "", 403)
	unknown, err := d.Dispatch(ctx, createEvent, operation.Create, "native-worker", time.Minute)
	if err != nil || unknown.Status != operation.Unknown {
		t.Fatalf("dispatch %+v %v", unknown, err)
	}
	pending, err := repo.ListNativeBatchWakeups(ctx, g, "", 10)
	if err != nil || len(pending) != 1 || pending[0].EventID != createEvent || pending[0].Status != operation.Unknown {
		t.Fatalf("native recovery wakeup: %+v %v", pending, err)
	}
	if _, err := d.Dispatch(ctx, createEvent, operation.Create, "native-worker", time.Minute); err == nil {
		t.Fatal("second CREATE dispatch accepted")
	}
	bdb.Close()
	d, bdb = newDispatcher()
	defer bdb.Close()
	created, err := d.Recover(ctx, createEvent, operation.Create, "native-recovery", time.Minute)
	if err != nil || created.Status != operation.Succeeded || created.ProviderResourceUID == "" {
		t.Fatalf("recover CREATE %+v %v", created, err)
	}
	// A separate accepted test task is leased and then revoked before any
	// Kubernetes call. Verify the post-commit preflight blocks the effect.
	raw = call(subject, "POST", path, "revocation-after-start", strings.Replace(body, "task-1", "task-revoke", 1), 202)
	var revoked workloadAcceptedResponse
	if json.Unmarshal(raw, &revoked) != nil || revoked.ComputeOperationID == "" {
		t.Fatal("revocation fixture")
	}
	observedRoute, err := route.ReadRouteCandidate(ctx, class.Route)
	if err != nil {
		t.Fatal(err)
	}
	started, err := repo.StartNativeBatchCreate(ctx, g, event(revoked.ComputeOperationID), "native-worker", time.Minute, class, observedRoute)
	if err != nil {
		t.Fatal(err)
	}
	grant("REVOKED")
	if err := repo.CheckNativeBatchEffect(ctx, g, started.Operation); !errors.Is(err, identity.ErrNativeBatchDenied) {
		t.Fatalf("post-start grant revocation %v", err)
	}
	binding, probeDB, err := provider.OpenDurablePostgresKueueJobBindingStore(ctx, os.Getenv("CCP_BATCH_BINDING_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer probeDB.Close()
	called := false
	fenced, err := provider.NewFencedServiceAccountBoundedBatchJobAdapterCandidate(api.String(), os.Getenv("CCP_REAL_ROUTE_CA"), os.Getenv("CCP_BATCH_WRITER_TOKEN"), binding, started.Batch, route, func(ctx context.Context, req provider.Request) error {
		called = true
		if req != started.Batch.Request() {
			return identity.ErrNativeBatchDenied
		}
		return repo.CheckNativeBatchEffect(ctx, g, started.Operation)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fenced.Apply(ctx, started.Batch.Request()); !errors.Is(err, identity.ErrNativeBatchDenied) || !called {
		t.Fatalf("provider POST did not check current authority: called=%t %v", called, err)
	}
	if _, err := repo.MarkOperationUnknown(ctx, tenant, revoked.ComputeOperationID, started.Operation.Version, started.Operation.LeaseOwner, started.Operation.FenceToken); err != nil {
		t.Fatal(err)
	}
	grant("ACTIVE")
	stopped, err := d.Recover(ctx, event(revoked.ComputeOperationID), operation.Create, "native-recovery", time.Minute)
	if err != nil || stopped.Status != operation.ManualReview || stopped.ProviderResourceUID != "" {
		t.Fatalf("no-effect observation was treated as retry permission: %+v %v", stopped, err)
	}
	if _, err := adminRepo.BeginProviderDrain(ctx, class.ProviderID, 1, "TEST_DRAIN"); err != nil {
		t.Fatal(err)
	}
	call(other, "DELETE", path+"/"+accept.WorkloadID, "bad-delete", "", 403)
	raw = call(subject, "DELETE", path+"/"+accept.WorkloadID, "delete-key", "", 202)
	var removal workloadDeleteAcceptedResponse
	if json.Unmarshal(raw, &removal) != nil || removal.ComputeOperationID == "" {
		t.Fatal("delete acceptance")
	}
	deleteEvent := event(removal.ComputeOperationID)
	grant("REVOKED")
	if _, err := d.Dispatch(ctx, deleteEvent, operation.Delete, "native-worker", time.Minute); !errors.Is(err, identity.ErrNativeBatchDenied) {
		t.Fatalf("revoked DELETE dispatch %v", err)
	}
	grant("ACTIVE")
	unknown, err = d.Dispatch(ctx, deleteEvent, operation.Delete, "native-worker", time.Minute)
	if err != nil || unknown.Status != operation.Unknown {
		t.Fatalf("dispatch DELETE %+v %v", unknown, err)
	}
	// Directory revocation does not suppress recording previously possible effects.
	grant("REVOKED")
	bdb.Close()
	d, bdb = newDispatcher()
	defer bdb.Close()
	removed, err := d.Recover(ctx, deleteEvent, operation.Delete, "native-recovery", time.Minute)
	if err != nil || removed.Status != operation.Succeeded {
		t.Fatalf("recover DELETE %+v %v", removed, err)
	}
	grant("ACTIVE")
	call(subject, "GET", path+"/"+accept.WorkloadID, "", "", 200)
	var phase string
	if err := db.QueryRowContext(ctx, "SELECT phase FROM public.compute_allocations WHERE allocation_id=$1", accept.AllocationID).Scan(&phase); err != nil || phase != "RELEASING" {
		t.Fatalf("physical release falsely claimed %s %v", phase, err)
	}
	t.Log("native dedicated mTLS principal -> actual acceptance -> locked journal dispatch -> suspended Job -> fresh recovery -> accepted DELETE -> actual UID-fenced API deletion -> recovery; no Node/Pod/real workload")
}

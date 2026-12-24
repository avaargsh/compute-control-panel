//go:build computeinterop

package httpapi

import (
	"context"
	"crypto/x509"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// Harness only: seed another pending CREATE for the same actual Runtime Run.
// The existing dynamic producer already seeded a PENDING DELETE following
// a test-only reconciled CREATE. No real provider action or Permit.
func TestServeProtectedComputeBindingCandidatePG(t *testing.T) {
	if os.Getenv("CCP_LIVE_BINDING_SERVER") != "1" {
		t.Skip("explicit disposable live binding server harness")
	}
	must := func(k string) string {
		t.Helper()
		v := os.Getenv(k)
		if v == "" {
			t.Fatalf("missing %s", k)
		}
		return v
	}
	dsn := must("CCP_DURABLE_INTEROP_DSN")
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ccp_binding_ci" || u.User == nil || u.User.Username() != "agent" {
		t.Fatal("expected isolated CCP DB")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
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
	const tenant = "tenant-1"
	const project = "project-1"
	const caller = "spiffe://cluster.local/ns/agent-runtime/sa/runtime"
	const key = "interop-create-live"
	var raw []byte
	var provider, pool string
	if err := db.QueryRowContext(ctx, `SELECT w.normalized_request,a.provider_id,a.pool_id
 FROM public.compute_workloads w JOIN public.compute_allocations a ON w.tenant_id=a.tenant_id AND w.workload_id=a.workload_id
 WHERE w.tenant_id=$1 AND w.workload_id='workload-stable'`, tenant).Scan(&raw, &provider, &pool); err != nil {
		t.Fatal(err)
	}
	request, normalized, digest, err := postgres.DecodeWorkloadCreate(raw)
	if err != nil || request.OwnerRef.ResourceID != must("CCP_DURABLE_RUNTIME_RUN") || request.ProjectID != project || request.Resources == nil {
		t.Fatalf("expected actual Runtime Run fixture: %v", err)
	}
	providerDigest, err := postgres.CreateOperationIntentDigest(digest)
	if err != nil {
		t.Fatal(err)
	}
	p := postgres.AcceptWorkloadParams{Caller: postgres.AcceptedCaller{Subject: caller, RequestDigest: digest},
		Workload: postgres.CreateWorkloadParams{WorkloadID: "workload-pending-live", TenantID: tenant, ProjectID: project, OwnerService: request.OwnerRef.Service, OwnerResourceType: request.OwnerRef.ResourceType, OwnerResourceID: request.OwnerRef.ResourceID,
			NormalizedRequest: normalized, RequestDigest: digest, IdempotencyKey: key, EventID: "binding-live-workload-event", CorrelationID: "binding-live-correlation"},
		AllocationID: "binding-live-allocation", ProviderID: provider, PoolID: pool, OperationEventID: "binding-live-operation-event",
		Operation: operation.Operation{ID: "binding-live-operation", TenantID: tenant, WorkloadID: "workload-pending-live", AllocationID: "binding-live-allocation", ProviderID: provider,
			Kind: operation.Create, Generation: 1, Version: 1, Status: operation.Pending, IdempotencyKey: postgres.CreateOperationIdempotencyKey(tenant, key), RequestDigest: providerDigest}}
	if _, created, err := repo.AcceptWorkload(ctx, p); err != nil || !created {
		t.Fatalf("wire fixture acceptance %v %v", created, err)
	}
	// Independent reader for compute evidence; never uses the fixture writer's credential.
	exec := func(q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE ROLE ccp_binding_reader LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS")
	exec("GRANT USAGE ON SCHEMA public TO ccp_binding_reader")
	exec("GRANT SELECT ON public.compute_workloads,public.compute_allocations,public.compute_operations,public.compute_outbox_events,public.compute_providers TO ccp_binding_reader")
	open := func(name string) (*sql.DB, *postgres.Repository) {
		t.Helper()
		v := *u
		v.User = url.User(name)
		x, err := sql.Open("pgx", v.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { x.Close() })
		r, err := postgres.NewRepository(x)
		if err != nil {
			t.Fatal(err)
		}
		var login string
		if err := x.QueryRowContext(ctx, "SELECT current_user").Scan(&login); err != nil || login != name {
			t.Fatal("wrong dedicated role")
		}
		return x, r
	}
	readerDB, reader := open("ccp_binding_reader")
	_, directory := open("ccp_binding_directory")
	for _, q := range []string{"SELECT * FROM public.compute_service_identities", "UPDATE public.compute_operations SET status=status WHERE false"} {
		_, err := readerDB.ExecContext(ctx, q)
		var se interface{ SQLState() string }
		if !errors.As(err, &se) || se.SQLState() != "42501" {
			t.Fatal("binding reader too privileged")
		}
	}
	opts, deps, ready, _, _ := p03MTLSFixture(t)
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(must(name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(read("CCP_BINDING_CA")) {
		t.Fatal("invalid isolated CA")
	}
	opts.CertificatePEM, opts.PrivateKeyPEM, opts.ClientRoots, opts.TrustDomain = read("CCP_BINDING_CERT"), read("CCP_BINDING_KEY"), roots, "platform.example"
	deps.ProtectedComputeBindingCandidate = &ProtectedComputeBindingCandidateOptions{Reader: reader, Directory: directory, GuardPeer: must("CCP_BINDING_GUARD_SPIFFE"), TenantID: tenant}
	ready.Store(true)
	srv, err := NewWorkloadMTLSServer(ready, deps, opts)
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
		_ = srv.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve: %v", err)
		}
	}()
	if err := os.WriteFile(must("CCP_BINDING_READY"), []byte("https://"+ln.Addr().String()), 0600); err != nil {
		t.Fatal(err)
	}
	// Wait for the independently running Guard network integration test.
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			t.Fatal("live wire harness timed out")
		case <-tick.C:
			if _, err := os.Stat(must("CCP_BINDING_STOP")); err == nil {
				return
			}
		}
	}
}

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
	"sync"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// Actual mTLS and PostgreSQL, fixture authorization only.
func TestAcceptedCreateCallerProvenanceRealMTLSPG(t *testing.T) {
	dsn := os.Getenv("CCP_CALLER_PROVENANCE_CI_DSN")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ccp_caller_ci" || u.User == nil || u.User.Username() != "agent" {
		t.Fatal("expected disposable loopback ccp_caller_ci database")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	repo, err := postgres.NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	const aID = "spiffe://cluster.local/ns/agent-runtime/sa/provenance-a"
	const bID = "spiffe://cluster.local/ns/agent-runtime/sa/provenance-b"
	const tenant = "tenant-caller-ci"
	const project = "project-caller-ci"
	for _, sid := range []string{aID, bID} {
		if _, err := db.ExecContext(ctx, `INSERT INTO public.compute_service_identities(spiffe_id,tenant_id,service_name,not_before)
		VALUES($1,$2,'agent-runtime',clock_timestamp()-interval '1 minute')`, sid, tenant); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO public.compute_service_project_grants(spiffe_id,tenant_id,project_id,granted_by,not_before)
		VALUES($1,$2,$3,'fixture-admin',clock_timestamp()-interval '1 minute')`, sid, tenant, project); err != nil {
			t.Fatal(err)
		}
	}
	if _, created, err := repo.RegisterProvider(ctx, postgres.ProviderRegistration{
		ProviderID: "caller-fixture-provider", ClusterScope: "caller-fixture", AdapterSource: "fixture", AdapterVersion: "v1",
		CapabilityDigest: "sha256:" + strings.Repeat("a", 64),
	}); err != nil || !created {
		t.Fatalf("register: %t %v", created, err)
	}
	opts, deps, ready, _, ca := p03MTLSFixture(t)
	deps.IdentityResolver = repo // real PostgreSQL identity directory, not a fixture resolver.
	deps.Create.Repository = repo
	var mu sync.Mutex
	var calls []string
	var selected int
	// Test-only authorizer/selector return acceptance, not a real Permit.
	deps.Create.Authorizer = workloadIntentTestAuthorizer(func(_ context.Context, p WorkloadPrincipal, r workloadintent.WorkloadCreateRequest, digest string) error {
		if p.TenantID != tenant || p.Service != "agent-runtime" || (p.Subject != aID && p.Subject != bID) ||
			r.ProjectID != project || r.OwnerRef.Service != "agent-runtime" || r.OwnerRef.ResourceType != "run" || r.OwnerRef.ResourceID != "run-fixture" || digest == "" {
			return errors.New("fixture scope denied")
		}
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, p.Subject)
		return nil
	})
	deps.Create.ProviderSelector = workloadIntentTestSelector(func(_ context.Context, p WorkloadPrincipal, r workloadintent.WorkloadCreateRequest) (WorkloadProviderSelection, error) {
		mu.Lock()
		defer mu.Unlock()
		selected++
		return WorkloadProviderSelection{ProviderID: "caller-fixture-provider", PoolID: "caller-fixture-pool"}, nil
	})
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
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	_, _, aCert := ca.leaf(t, aID, false)
	_, _, bCert := ca.leaf(t, bID, false)
	const body = `{"api_version":"compute.platform/v1","project_id":"project-caller-ci","owner_ref":{"service":"agent-runtime","resource_type":"run","resource_id":"run-fixture"},"resources":{"cpu":"2","memory":"4Gi","accelerators":[{"vendor":"nvidia","model":"H100","count":2}]}}`
	post := func(cert tls.Certificate, want int) workloadAcceptedResponse {
		t.Helper()
		tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}}, DisableKeepAlives: true}
		defer tr.CloseIdleConnections()
		req, err := http.NewRequestWithContext(ctx, "POST", "https://"+ln.Addr().String()+"/api/v1/workloads", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "same-caller-ci-key")
		res, err := (&http.Client{Transport: tr}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want {
			t.Fatalf("status=%d want=%d: %s %v", res.StatusCode, want, raw, err)
		}
		var got workloadAcceptedResponse
		if want == 202 && json.Unmarshal(raw, &got) != nil {
			t.Fatal("cannot decode accepted receipt")
		}
		return got
	}
	first := post(aCert, 202)
	replay := post(bCert, 202) // both are separately authenticated and fixture-authorized; not an authorization bypass claim.
	if first != replay {
		t.Fatal("exact authorized service replay changed receipt")
	}
	var eventID, workloadJSON, allocationJSON, operationJSON, eventsJSON string
	if err := db.QueryRowContext(ctx, `SELECT row_to_json(w)::text,row_to_json(a)::text,row_to_json(o)::text
		FROM public.compute_workloads w JOIN public.compute_allocations a ON a.tenant_id=w.tenant_id AND a.workload_id=w.workload_id
		JOIN public.compute_operations o ON o.tenant_id=w.tenant_id AND o.workload_id=w.workload_id
		WHERE w.tenant_id=$1 AND w.workload_id=$2`, tenant, first.WorkloadID).Scan(&workloadJSON, &allocationJSON, &operationJSON); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT event_id FROM public.compute_outbox_events WHERE tenant_id=$1 AND aggregate_id=$2 AND event_type='compute.operation.pending.v1'`, tenant, first.ComputeOperationID).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT jsonb_agg(to_jsonb(e))::text FROM public.compute_outbox_events e WHERE tenant_id=$1 AND aggregate_id IN ($2,$3)`, tenant, first.WorkloadID, first.ComputeOperationID).Scan(&eventsJSON); err != nil {
		t.Fatal(err)
	}
	for _, persisted := range []string{workloadJSON, allocationJSON, eventsJSON} {
		if strings.Contains(persisted, aID) || strings.Contains(persisted, bID) {
			t.Fatal("caller must not leak into outbox or unrelated projections")
		}
	}
	if !strings.Contains(operationJSON, aID) || strings.Contains(operationJSON, bID) {
		t.Fatal("first caller not persisted")
	}
	assertCaller := func() {
		t.Helper()
		c, err := repo.ReadAcceptedCallerCandidate(ctx, tenant, eventID, operation.Create)
		_, _, want, decodeErr := postgres.DecodeWorkloadCreate([]byte(body))
		if err != nil || decodeErr != nil || c.Subject != aID || c.RequestDigest != want {
			t.Fatalf("provenance=%+v err=%v decode=%v", c, err, decodeErr)
		}
	}
	assertCaller()
	if _, err := db.ExecContext(ctx, `UPDATE public.compute_operations SET accepted_caller_subject=$1 WHERE tenant_id=$2 AND compute_operation_id=$3`, bID, tenant, first.ComputeOperationID); err == nil {
		t.Fatal("first caller mutable")
	}
	if _, err := db.ExecContext(ctx, `UPDATE public.compute_operations SET accepted_request_digest='sha256:'||repeat('b',64) WHERE tenant_id=$1 AND compute_operation_id=$2`, tenant, first.ComputeOperationID); err == nil {
		t.Fatal("request digest mutable")
	}
	if _, err := db.ExecContext(ctx, `UPDATE public.compute_service_identities SET status='REVOKED' WHERE spiffe_id=$1`, aID); err != nil {
		t.Fatal(err)
	}
	_ = post(aCert, 401)
	if got := post(bCert, 202); got != first {
		t.Fatal("separately authorized replay changed receipt")
	}
	assertCaller()
	wake, err := repo.GetAcceptedCreateWakeup(ctx, tenant, eventID)
	if err != nil || wake.Acceptance.Operation.ID != first.ComputeOperationID || wake.Intent.OwnerRef.ResourceID != "run-fixture" {
		t.Fatalf("could not read durable acceptance: %+v %v", wake, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if selected != 1 || len(calls) != 3 || calls[0] != aID || calls[1] != bID || calls[2] != bID {
		t.Fatalf("actual mTLS principals not distinguished: selections=%d calls=%v", selected, calls)
	}
	t.Log("first verified caller remains immutable through separately authorized replay and revocation; no actual provider effect or Guard Permit")
}

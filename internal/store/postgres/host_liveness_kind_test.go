package postgres

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/kubeinventory"
	"github.com/avaargsh/compute-control-panel/internal/pdtest"
)

// TestKindHostLivenessPostgres is disposable L2 acceptance, not GPU evidence.
// Only setup and revocation use administrative database credentials. The
// host writes, Observer reads and Kubernetes Lease reads use separate identities.
func TestKindHostLivenessPostgres(t *testing.T) {
	if os.Getenv("CCP_KIND_HOST_LIVENESS_SMOKE") != "1" {
		t.Skip("requires the disposable joint PostgreSQL/kind workflow")
	}
	required := func(name string) string {
		t.Helper()
		value := os.Getenv(name)
		if value == "" {
			t.Fatalf("missing joint integration environment %s", name)
		}
		return value
	}
	_ = required("DATABASE_URL")
	nodeName, nodeUID := required("CCP_KIND_LEASE_NODE"), required("CCP_KIND_LEASE_NODE_UID")
	admin := openIntegrationDB(t)
	repo, err := NewRepository(admin)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	provider := providerRegistrationFixture(t)
	if _, created, err := repo.RegisterProvider(ctx, provider); err != nil || !created {
		t.Fatalf("register fixture provider: created=%t err=%v", created, err)
	}
	hostID := "host-kind-" + randomSuffix(t)
	binding := hostidentity.Binding{
		HostID: hostID, ProviderID: provider.ProviderID, ClusterScope: provider.ClusterScope,
		NodeUID: nodeUID, Subject: "spiffe://ccp.example/host/" + hostID,
	}
	if _, err := admin.ExecContext(ctx, `
		INSERT INTO public.compute_host_identity_bindings
			(host_id, provider_id, cluster_scope, node_uid, subject)
		VALUES($1,$2,$3,$4,$5)
	`, binding.HostID, binding.ProviderID, binding.ClusterScope, binding.NodeUID, binding.Subject); err != nil {
		t.Fatal(err)
	}
	tenant := "tenant-kind-" + randomSuffix(t)
	provisionHostSessionSubjectGrant(t, admin, binding, tenant)
	writer, err := hostSessionWriterDB(t)
	if err != nil {
		t.Fatal(err)
	}
	writerRepo, err := NewRepository(writer)
	if err != nil {
		t.Fatal(err)
	}
	session, err := writerRepo.StartAuthenticatedHostSession(ctx, AuthenticatedHostSessionStartRequest{
		Subject: binding.Subject, RequestID: "kind-start-" + randomSuffix(t), TTL: 2 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if disposition, _, err := writerRepo.RecordAuthenticatedHostHeartbeat(ctx, AuthenticatedHostHeartbeatRequest{
		Subject: binding.Subject, Epoch: session.Epoch, SessionID: session.SessionID,
		Sequence: 1, Digest: "sha256:" + strings.Repeat("a", 64),
	}); err != nil || disposition != hostidentity.Accept {
		t.Fatalf("fixture heartbeat=%s err=%v", disposition, err)
	}
	makeReader := func(token string) *kubeinventory.Reader {
		t.Helper()
		r, err := kubeinventory.NewReader(kubeinventory.Config{
			APIServer: required("CCP_KIND_API_SERVER"), CAFile: required("CCP_KIND_CA_FILE"),
			TokenFile: token, ClusterID: binding.ClusterScope, TenantID: tenant, ProjectID: "project-kind",
			ResourceNames: []string{"nvidia.com/gpu"}, ObservationTTL: time.Minute, Timeout: 5 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	reader := makeReader(required("CCP_KIND_LEASE_TOKEN_FILE"))
	openObserver := func() *sql.DB {
		t.Helper()
		db, err := sql.Open("pgx", required("CCP_KIND_OBSERVER_DSN"))
		if err != nil {
			t.Fatal("open disposable Observer login failed")
		}
		t.Cleanup(func() { _ = db.Close() })
		var sessionUser, currentUser string
		if err := db.QueryRowContext(ctx, "SELECT session_user, current_user").Scan(&sessionUser, &currentUser); err != nil ||
			sessionUser != "ccp_host_observer" || currentUser != sessionUser {
			t.Fatal("expected independent Observer database login")
		}
		for _, statement := range []string{
			"SELECT session_id FROM public.compute_host_sessions",
			"SELECT digest FROM public.compute_host_session_heartbeats",
			"SELECT subject FROM public.compute_host_identity_subject_grants",
			"DELETE FROM public.compute_host_session_heartbeats WHERE false",
			"SELECT * FROM public.compute_host_session_start_authenticated('forbidden',0,'forbidden',30)",
		} {
			if _, err := db.ExecContext(ctx, statement); hostSessionSQLState(err) != "42501" {
				t.Fatalf("Observer login unexpectedly permitted %q: %v", statement, err)
			}
		}
		return db
	}
	observer := openObserver()
	observe := func(reader boundNodeLeaseReader) (hostidentity.HostLiveness, error) {
		return observeRestrictedHostLiveness(ctx, observer, tenant, binding, "project-kind", nodeName, reader, time.Minute, time.Minute, 10*time.Second)
	}
	// The real kubelet renews its Lease; a concurrent renewal can legitimately
	// invalidate one double-read. Retry only uncorroborated snapshots, bounded.
	var live hostidentity.HostLiveness
	for attempt := 0; attempt < 5; attempt++ {
		live, err = observe(reader)
		if err != nil {
			t.Fatal(err)
		}
		if live.Corroborated {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
	if !live.Corroborated || live.ExpiresAt.IsZero() {
		t.Fatalf("real joint L2 evidence not corroborated: %+v", live)
	}
	if err := observer.Close(); err != nil {
		t.Fatal(err)
	}
	observer = openObserver()
	reloaded, err := readRestrictedHostHeartbeat(ctx, observer, tenant, binding, time.Minute)
	if err != nil || reloaded.Epoch != session.Epoch || reloaded.Sequence != 1 || reloaded.Freshness.State != hostidentity.HeartbeatFresh {
		t.Fatalf("independent Observer reconnect lost durable receipt: %+v err=%v", reloaded, err)
	}
	if got, err := readRestrictedHostHeartbeat(ctx, observer, tenant+"-foreign", binding, time.Minute); !errors.Is(err, ErrHostSessionUnauthorized) || got != (hostHeartbeatObservation{}) {
		t.Fatalf("foreign tenant read: %+v err=%v", got, err)
	}
	denied := makeReader(required("CCP_KIND_DENIED_TOKEN_FILE"))
	if got, err := observe(denied); !errors.Is(err, kubeinventory.ErrForbidden) || got.Corroborated || !got.ExpiresAt.IsZero() {
		t.Fatalf("unprivileged Kubernetes identity accepted: %+v err=%v", got, err)
	}
	// Use a fixture-only independently pinned pool route and signed synthetic
	// GPU declaration, but obtain both host receipts from the real restricted
	// PostgreSQL observer and real Kubernetes API. No admin read fallback.
	pool := pd.InventoryPoolBinding{
		Scope:      pd.Scope{Tenant: tenant, Project: "project-kind", Pool: "pool-kind", Model: "model-kind", GPU: "gpu-kind", Shape: "shape-kind", Fabric: "fabric-kind"},
		ProviderID: binding.ProviderID, ClusterUID: "fixture-cluster-uid",
	}
	scope := hostidentity.ObservationScope{TenantID: tenant, HostID: binding.HostID, ProviderID: binding.ProviderID, ClusterScope: binding.ClusterScope, NodeUID: binding.NodeUID}
	authority, signed := pdtest.SignedPool(t, reloaded.ObservedAt, pool, binding.NodeUID)
	resolvePool := func(ctx context.Context, target pd.InventoryPoolBinding) (pd.InventoryPoolHostAuthority, error) {
		if target != pool {
			return pd.InventoryPoolHostAuthority{}, pd.ErrUnproven
		}
		liveness, err := observeRestrictedHostLiveness(ctx, observer, tenant, binding, "project-kind", nodeName, reader, time.Minute, time.Minute, 10*time.Second)
		if err != nil {
			return pd.InventoryPoolHostAuthority{}, err
		}
		receipt, ok := liveness.Receipt()
		if !ok {
			return pd.InventoryPoolHostAuthority{}, pd.ErrUnproven
		}
		clock, err := readRestrictedHostHeartbeat(ctx, observer, tenant, binding, time.Minute)
		if err != nil {
			return pd.InventoryPoolHostAuthority{}, err
		}
		if clock.Epoch != session.Epoch || clock.Sequence != 1 || clock.Freshness.State != hostidentity.HeartbeatFresh {
			return pd.InventoryPoolHostAuthority{}, pd.ErrUnproven
		}
		a := authority
		a.ObservedAt = clock.ObservedAt
		return pd.InventoryPoolHostAuthority{
			Authority: a,
			Hosts:     []pd.PoolHostObservation{{Route: pd.PoolHostRoute{Pool: pool, Host: scope}, Receipt: receipt}},
		}, nil
	}
	evidenceReads := 0
	readEvidence := func(_ context.Context, fence pd.InventoryRevisionFence) (pd.InventoryPoolEvidence, error) {
		if fence != authority.Fence {
			return pd.InventoryPoolEvidence{}, pd.ErrUnproven
		}
		evidenceReads++
		return signed, nil
	}
	var view pd.InventoryPoolView
	for attempt := 0; attempt < 5; attempt++ {
		view, err = pd.ReadInventoryPoolViewWithHosts(ctx, pool, resolvePool, readEvidence, 10*time.Second)
		if err == nil {
			break
		}
		if !errors.Is(err, pd.ErrUnproven) {
			t.Fatal(err)
		}
		// A real kubelet may renew its Lease between the two reads.
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
	if err != nil || view.DeclaredDevices != 1 || view.Coverage.DeclaredFreeOnCoveredHosts != 1 ||
		view.Coverage.DeclaredFreeWithoutCoverage != 0 || view.Coverage.DeclaredNonFree != 0 ||
		view.Coverage.PhysicalCapacityVerified || !view.Coverage.ExpiresAt.Before(reloaded.ObservedAt.Add(time.Minute)) {
		t.Fatalf("signed pool read with real host observation: %+v err=%v", view, err)
	}
	// Execute the genuine Lease read, then revoke in PostgreSQL before the
	// second database observation. No injected success or synthetic Lease.
	revoked := false
	revoking := testBoundLeaseReader(func(ctx context.Context, scope hostidentity.ObservationScope, projects []string, name string, age time.Duration) (hostidentity.NodeLeaseEvidence, error) {
		evidence, err := reader.ObserveBoundNodeLease(ctx, scope, projects, name, age)
		if err != nil {
			return hostidentity.NodeLeaseEvidence{}, err
		}
		if _, err := admin.ExecContext(ctx, `
			UPDATE public.compute_host_identity_subject_grants
			SET revoked_at=pg_catalog.clock_timestamp(), revocation_reason='KIND_JOINT_TEST'
			WHERE subject=$1
		`, binding.Subject); err != nil {
			return hostidentity.NodeLeaseEvidence{}, err
		}
		revoked = true
		return evidence, nil
	})
	if got, err := observe(revoking); !revoked || !errors.Is(err, ErrHostSessionUnauthorized) || got.Corroborated || !got.ExpiresAt.IsZero() {
		t.Fatalf("revocation did not fence joint evidence: revoked=%t result=%+v err=%v", revoked, got, err)
	}
	if err := observer.Close(); err != nil {
		t.Fatal(err)
	}
	observer = openObserver()
	if got, err := readRestrictedHostHeartbeat(ctx, observer, tenant, binding, time.Minute); !errors.Is(err, ErrHostSessionUnauthorized) || got != (hostHeartbeatObservation{}) {
		t.Fatalf("reconnect accepted revoked subject: %+v err=%v", got, err)
	}
	readsBefore := evidenceReads
	if got, err := pd.ReadInventoryPoolViewWithHosts(ctx, pool, resolvePool, readEvidence, 10*time.Second); err == nil || got != (pd.InventoryPoolView{}) || evidenceReads != readsBefore {
		t.Fatalf("revoked host retained pool coverage: %+v err=%v", got, err)
	}
	t.Log("kind_pool_host_receipt=PASS postgres=real kubelet=real gpu_inventory=fixture physical_capacity=false")
	t.Log("verified independent execute-only PostgreSQL Observer login + UID-bound Kubernetes Lease L2; no physical GPU evidence")
}

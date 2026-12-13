package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/identity"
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
	// The display projection consumes the actual bracketed receipt, not a
	// synthetic Host or GPU row. Use the Observer database clock.
	scope := hostidentity.ObservationScope{
		TenantID: tenant, HostID: binding.HostID, ProviderID: binding.ProviderID,
		ClusterScope: binding.ClusterScope, NodeUID: binding.NodeUID,
	}
	receipt, ok := live.Receipt()
	if !ok {
		t.Fatal("joint observation missing bracketed receipt")
	}
	var projectionNow time.Time
	if err := observer.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&projectionNow); err != nil {
		t.Fatal("read Observer projection clock:", err)
	}
	projection, ok := receipt.InventoryEvidence(scope, projectionNow)
	if !ok || projection.HostID != binding.HostID || projection.ProviderID != binding.ProviderID ||
		projection.ClusterScope != binding.ClusterScope || projection.NodeUID != nodeUID ||
		projection.NodeResourceVersion == "" || projection.LeaseUID == "" || projection.LeaseResourceVersion == "" ||
		projection.LastRecordedAt.IsZero() || projection.ObservedAt.Before(projection.LastRecordedAt) ||
		projection.ObservedAt.After(projectionNow) || !projection.ExpiresAt.Equal(live.ExpiresAt) {
		t.Fatal("joint observation failed sanitized projection")
	}
	encoded, err := json.Marshal(projection)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	allowed := []string{"host_id", "provider_id", "cluster_scope", "node_uid", "node_resource_version", "lease_uid", "lease_resource_version", "last_recorded_at", "observed_at", "expires_at"}
	if len(fields) != len(allowed) {
		t.Fatal("unexpected Host Inventory JSON field count")
	}
	for _, key := range allowed {
		if _, ok := fields[key]; !ok {
			t.Fatalf("missing Host Inventory JSON field %s", key)
		}
	}
	foreignScope := scope
	foreignScope.TenantID += "-foreign"
	if got, ok := receipt.InventoryEvidence(foreignScope, projectionNow); ok || got != (hostidentity.HostInventoryEvidence{}) {
		t.Fatal("foreign scope obtained inventory evidence")
	}
	if got, ok := receipt.InventoryEvidence(scope, projection.ExpiresAt); ok || got != (hostidentity.HostInventoryEvidence{}) {
		t.Fatal("expired receipt obtained inventory evidence")
	}
	if got, err := observeRestrictedHostLiveness(ctx, observer, tenant, binding, "project-kind-foreign", nodeName, reader, time.Minute, time.Minute, 10*time.Second); !errors.Is(err, kubeinventory.ErrScope) || got.Corroborated {
		t.Fatalf("foreign project observation not denied: %v", err)
	} else if _, ok := got.Receipt(); ok {
		t.Fatal("foreign project obtained a receipt")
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
	// Persist the actual test host route and independently registered signer
	// keys. The physical cluster UID and GPU inventory remain fixtures.
	pool := pd.InventoryPoolBinding{
		Scope:      pd.Scope{Tenant: tenant, Project: "project-kind", Pool: "pool-kind", Model: "model-kind", GPU: "gpu-kind", Shape: "shape-kind", Fabric: "fabric-kind"},
		ProviderID: binding.ProviderID, ClusterUID: "fixture-cluster-uid",
	}
	authority, signed := pdtest.SignedPool(t, reloaded.ObservedAt, pool, binding.NodeUID)
	principal := identity.WorkloadPrincipal{TenantID: tenant, Subject: "spiffe://fixture/pool-" + randomSuffix(t), Service: "pool-reader", ProjectIDs: []string{pool.Scope.Project}}
	grantID := "grant-kind-" + randomSuffix(t)
	tx, err := admin.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO public.compute_pool_revisions(tenant_id,pool_id,revision,spec,spec_digest,created_by)
		VALUES($1,'pool-kind',1,'{"schema_version":1,"provider_refs":[],"accelerator_refs":[]}','sha256:'||repeat('a',64),'fixture')`, tenant)
	exec(`INSERT INTO public.compute_pools(tenant_id,pool_id,state,current_revision,version,created_by,updated_by,last_action,last_reason_code)
		VALUES($1,'pool-kind','DRAFT',1,1,'fixture','fixture','CREATED','CREATED')`, tenant)
	exec(`UPDATE public.compute_pools SET state='ACTIVE',version=2,last_action='STATE_TRANSITIONED',last_reason_code='ACTIVATED' WHERE tenant_id=$1 AND pool_id='pool-kind'`, tenant)
	exec(`INSERT INTO public.compute_project_revisions(tenant_id,project_id,revision,spec,spec_digest,created_by)
		VALUES($1,'project-kind',1,'{"schema_version":1,"pool_refs":[{"pool_id":"pool-kind","revision":1}]}','sha256:'||repeat('a',64),'fixture')`, tenant)
	exec(`INSERT INTO public.compute_project_pool_revision_refs(tenant_id,project_id,project_revision,pool_id,pool_revision)
		VALUES($1,'project-kind',1,'pool-kind',1)`, tenant)
	exec(`INSERT INTO public.compute_projects(tenant_id,project_id,state,current_revision,version,created_by,updated_by,last_action,last_reason_code)
		VALUES($1,'project-kind','ACTIVE',1,1,'fixture','fixture','CREATED','CREATED')`, tenant)
	exec(`INSERT INTO public.compute_service_identities(spiffe_id,tenant_id,service_name) VALUES($1,$2,'pool-reader')`, principal.Subject, tenant)
	exec(`INSERT INTO public.compute_service_project_grants(spiffe_id,tenant_id,project_id,granted_by) VALUES($1,$2,'project-kind','fixture')`, principal.Subject, tenant)
	exec(`INSERT INTO public.compute_pool_provider_revision_routes(tenant_id,pool_id,pool_revision,provider_id,cluster_scope,cluster_uid,topology_revision)
		VALUES($1,'pool-kind',1,$2,$3,$4,1)`, tenant, binding.ProviderID, binding.ClusterScope, pool.ClusterUID)
	exec(`INSERT INTO public.compute_pool_read_grants(grant_id,subject,tenant_id,project_id,project_revision,pool_id,pool_revision,provider_id,model_id,gpu_id,shape_id,fabric_id,not_before,expires_at)
		VALUES($1,$2,$3,'project-kind',1,'pool-kind',1,$4,'model-kind','gpu-kind','shape-kind','fabric-kind',clock_timestamp(),clock_timestamp()+interval '1 minute')`, grantID, principal.Subject, tenant, binding.ProviderID)
	for role, policy := range map[string]pd.SourcePolicy{"INVENTORY": authority.Policies.Inventory, "ALIASES": authority.Policies.Aliases, "HEALTH": authority.Policies.Health, "OCCUPANCY": authority.Policies.Occupancy} {
		exec(`INSERT INTO public.compute_pool_source_keys(tenant_id,project_id,pool_id,provider_id,cluster_uid,pool_revision,topology_revision,model_id,gpu_id,shape_id,fabric_id,source_role,key_id,adapter_id,public_key,valid_from,valid_until,maximum_age_seconds)
		VALUES($1,'project-kind','pool-kind',$2,$3,1,1,'model-kind','gpu-kind','shape-kind','fabric-kind',$4,$5,$6,$7,$8,$9,60)`, tenant, binding.ProviderID, pool.ClusterUID, role, policy.KeyID, policy.AdapterID, []byte(policy.PublicKey), policy.ValidFrom, policy.ValidUntil)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	grantDB, err := sql.Open("pgx", required("CCP_KIND_POOL_GRANT_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer grantDB.Close()
	var grantUser string
	if err := grantDB.QueryRowContext(ctx, "SELECT session_user").Scan(&grantUser); err != nil || grantUser != "ccp_pool_kind_reader" {
		t.Fatal("expected independent Pool grant login")
	}
	if _, err := grantDB.ExecContext(ctx, "SELECT * FROM public.compute_pool_grant_host_routes"); hostSessionSQLState(err) != "42501" {
		t.Fatalf("grant reader can inspect raw routes: %v", err)
	}
	if err := CheckPoolReaderDeployment(ctx, grantDB, "ccp_pool_kind_reader", true); err != nil {
		t.Fatalf("full pool host-route deployment preflight: %v", err)
	}
	t.Log("kind_pool_reader_preflight=PASS postgres=real host_routes=required")
	grants, err := NewPoolGrantReader(grantDB)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := grants.Read(ctx, principal, pool)
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := NewPoolHostAuthorityResolver(grants, observer, reader, time.Minute, time.Minute, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := resolver(ctx, grant); err != nil || len(got.Hosts) != 0 {
		t.Fatalf("enrollment incorrectly grants consumer host route: %+v err=%v", got, err)
	}
	readGrant := func(ctx context.Context, target pd.InventoryPoolBinding) (pd.PoolGrantSnapshot, error) {
		return grants.Read(ctx, principal, target)
	}
	readHostInventory := func() ([]hostidentity.HostInventoryEvidence, error) {
		return pd.ReadPoolHostInventory(ctx, pool, readGrant, resolver, 10*time.Second)
	}
	if got, err := readHostInventory(); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("authorized empty host routes: %v", err)
	}
	foreignPrincipal := principal
	foreignPrincipal.ProjectIDs = []string{"foreign-project"}
	if got, err := pd.ReadPoolHostInventory(ctx, pool, func(ctx context.Context, target pd.InventoryPoolBinding) (pd.PoolGrantSnapshot, error) {
		return grants.Read(ctx, foreignPrincipal, target)
	}, func(context.Context, pd.PoolGrantSnapshot) (pd.InventoryPoolHostAuthority, error) {
		t.Fatal("foreign principal reached Host Observer")
		return pd.InventoryPoolHostAuthority{}, pd.ErrUnproven
	}, 10*time.Second); !errors.Is(err, pd.ErrUnproven) || got != nil {
		t.Fatal("foreign principal obtained inventory evidence")
	}
	if _, err := admin.ExecContext(ctx, "INSERT INTO public.compute_pool_grant_host_routes(grant_id,host_id,node_name) VALUES($1,$2,$3)", grantID, binding.HostID, nodeName); err != nil {
		t.Fatal(err)
	}
	resolvePool := func(ctx context.Context, target pd.InventoryPoolBinding) (pd.InventoryPoolHostAuthority, error) {
		if target != pool {
			return pd.InventoryPoolHostAuthority{}, pd.ErrUnproven
		}
		return resolver(ctx, grant)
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
	// Exercise the new project-scoped read with the same restricted database
	// and Kubernetes identities. Retry only unproven reads because kubelet
	// may legitimately renew a Lease between the two complete resolutions.
	var inventory []hostidentity.HostInventoryEvidence
	for attempt := 0; attempt < 5; attempt++ {
		inventory, err = readHostInventory()
		if err == nil {
			break
		}
		if !errors.Is(err, pd.ErrUnproven) {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
	if err != nil || len(inventory) != 1 {
		t.Fatalf("authorized Host Inventory read failed: %v", err)
	}
	item := inventory[0]
	if item.HostID != binding.HostID || item.ProviderID != binding.ProviderID ||
		item.ClusterScope != binding.ClusterScope || item.NodeUID != nodeUID ||
		item.LeaseUID == "" || item.NodeResourceVersion == "" || item.LeaseResourceVersion == "" ||
		!item.ObservedAt.Before(item.ExpiresAt) || item.ExpiresAt.After(grant.ExpiresAt) {
		t.Fatal("authorized Host Inventory evidence is not bound to the persisted route")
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
	} else if _, ok := got.Receipt(); ok {
		t.Fatal("revoked observation produced a new receipt")
	}
	if err := observer.Close(); err != nil {
		t.Fatal(err)
	}
	observer = openObserver()
	if got, err := readRestrictedHostHeartbeat(ctx, observer, tenant, binding, time.Minute); !errors.Is(err, ErrHostSessionUnauthorized) || got != (hostHeartbeatObservation{}) {
		t.Fatalf("reconnect accepted revoked subject: %+v err=%v", got, err)
	}
	resolver, err = NewPoolHostAuthorityResolver(grants, observer, reader, time.Minute, time.Minute, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := readHostInventory(); !errors.Is(err, pd.ErrUnproven) || got != nil {
		t.Fatal("revoked Host retained authorized inventory evidence")
	}
	readsBefore := evidenceReads
	if got, err := pd.ReadInventoryPoolViewWithHosts(ctx, pool, resolvePool, readEvidence, 10*time.Second); err == nil || got != (pd.InventoryPoolView{}) || evidenceReads != readsBefore {
		t.Fatalf("revoked host retained pool coverage: %+v err=%v", got, err)
	}
	if _, err := admin.ExecContext(ctx, "INSERT INTO public.compute_pool_grant_host_revocations(grant_id,host_id,reason) VALUES($1,$2,'fixture-revoke')", grantID, binding.HostID); err != nil {
		t.Fatal(err)
	}
	if got, err := grants.readPoolHostRoutes(ctx, grant); err != nil || len(got) != 0 {
		t.Fatalf("revoked route remains visible: %+v err=%v", got, err)
	}
	if got, err := readHostInventory(); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("revoked route retained authorized inventory: %v", err)
	}
	t.Log("kind_host_inventory_authorized_read=PASS postgres=real kubelet=real project=restricted no_route=empty foreign=denied route=bound host_revocation=denied route_revocation=empty physical_gpu=false")
	t.Log("kind_host_inventory_projection=PASS postgres=real kubelet=real fields=10 foreign_scope=denied foreign_project=denied expiry=denied revoked_read=denied physical_gpu=false")
	t.Log("kind_pool_persisted_authority=PASS postgres=real kubelet=real grant=restricted signer=database gpu_inventory=fixture physical_capacity=false")
	t.Log("kind_pool_host_receipt=PASS postgres=real kubelet=real gpu_inventory=fixture physical_capacity=false")
	t.Log("verified independent execute-only PostgreSQL Observer login + UID-bound Kubernetes Lease L2; no physical GPU evidence")
}

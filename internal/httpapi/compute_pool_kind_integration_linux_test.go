package httpapi

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/kubeinventory"
	"github.com/avaargsh/compute-control-panel/internal/pdtest"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// TestKindComputePoolHTTP composes the existing unmounted candidate at its
// deployment seams. The script supplies a new kind cluster and independently
// obtained cluster/Node UIDs; all database writes are disposable fixture setup.
// Signed GPU inventory is synthetic, not physical availability or allocation.
func TestKindComputePoolHTTP(t *testing.T) {
	if os.Getenv("CCP_KIND_HOST_LIVENESS_SMOKE") != "1" {
		t.Skip("requires disposable joint PostgreSQL/kind workflow")
	}
	if os.Getenv("CCP_DISPOSABLE_KIND_SMOKE") != "1" {
		t.Fatal("explicit disposable environment opt-in required")
	}
	required := func(name string) string {
		t.Helper()
		if value := os.Getenv(name); value != "" {
			return value
		}
		t.Fatalf("missing joint integration setting %s", name)
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	defer cancel()
	adminURL, err := url.Parse(required("DATABASE_URL"))
	if err != nil || adminURL.Hostname() != "127.0.0.1" || adminURL.Path != "/postgres" {
		t.Fatal("expected disposable loopback PostgreSQL database")
	}
	open := func(raw, role string) *sql.DB {
		t.Helper()
		u, err := url.Parse(raw)
		if err != nil || u.Host != adminURL.Host || u.Path != adminURL.Path {
			t.Fatal("database identity differs from disposable fixture endpoint")
		}
		db, err := sql.Open("pgx", raw)
		if err != nil {
			t.Fatal("open disposable database failed")
		}
		t.Cleanup(func() { _ = db.Close() })
		var session, effective string
		if err := db.QueryRowContext(ctx, "SELECT session_user,current_user").Scan(&session, &effective); err != nil || session != role || effective != role {
			t.Fatalf("expected independent %s login", role)
		}
		return db
	}
	admin := open(adminURL.String(), "postgres")
	identityDB := open(required("CCP_KIND_POOL_IDENTITY_DSN"), "ccp_pool_kind_identity")
	grantDB := open(required("CCP_KIND_POOL_GRANT_DSN"), "ccp_pool_kind_reader")
	observer := open(required("CCP_KIND_OBSERVER_DSN"), "ccp_host_observer")
	writerURL := *adminURL
	writerURL.User = url.UserPassword("ccp_host_session_writer", "host-session-ci-only")
	writer := open(writerURL.String(), "ccp_host_session_writer")
	if err := postgres.CheckPoolReadDeployment(ctx, identityDB, grantDB, "ccp_pool_kind_identity", "ccp_pool_kind_reader", true); err != nil {
		t.Fatalf("paired host-route deployment preflight: %v", err)
	}
	for _, db := range []*sql.DB{observer, writer} {
		if _, err := db.ExecContext(ctx, "SELECT session_id FROM public.compute_host_sessions"); err == nil {
			t.Fatal("restricted HostSession login can read raw sessions")
		} else {
			var state interface{ SQLState() string }
			if !errors.As(err, &state) || state.SQLState() != "42501" {
				t.Fatalf("expected PostgreSQL insufficient_privilege, got %v", err)
			}
		}
	}
	newRepo := func(db *sql.DB) *postgres.Repository {
		t.Helper()
		repo, err := postgres.NewRepository(db)
		if err != nil {
			t.Fatal(err)
		}
		return repo
	}
	suffix := providerManagementTestSuffix(t)
	nodeName, nodeUID := required("CCP_KIND_LEASE_NODE"), required("CCP_KIND_LEASE_NODE_UID")
	clusterUID := required("CCP_KIND_CLUSTER_UID")
	tenant, subject, grantID := "tenant-pool-http-"+suffix, "spiffe://fixture/pool-http-"+suffix, "grant-pool-http-"+suffix
	clusterScope := "kind-pool-http-" + suffix
	pool := pd.InventoryPoolBinding{
		Scope:      pd.Scope{Tenant: tenant, Project: "project-kind", Pool: "pool-kind", Model: "model-kind", GPU: "gpu-kind", Shape: "shape-kind", Fabric: "fabric-kind"},
		ProviderID: "provider-pool-http-" + suffix, ClusterUID: clusterUID,
	}
	host := hostidentity.Binding{HostID: "host-pool-http-" + suffix, ProviderID: pool.ProviderID, ClusterScope: clusterScope,
		NodeUID: nodeUID, Subject: "spiffe://ccp.example/host/host-pool-http-" + suffix}
	if _, created, err := newRepo(admin).RegisterProvider(ctx, postgres.ProviderRegistration{
		ProviderID: pool.ProviderID, ClusterScope: clusterScope, AdapterSource: "kubernetes", AdapterVersion: "v1", CapabilityDigest: "sha256:" + strings.Repeat("a", 64),
	}); err != nil || !created {
		t.Fatalf("register disposable provider: created=%t err=%v", created, err)
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := admin.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO public.compute_host_identity_bindings(host_id,provider_id,cluster_scope,node_uid,subject) VALUES($1,$2,$3,$4,$5)`, host.HostID, host.ProviderID, host.ClusterScope, host.NodeUID, host.Subject)
	exec(`INSERT INTO public.compute_host_identity_subject_grants(subject,tenant_id,service_name,host_id,provider_id,cluster_scope,node_uid) VALUES($1,$2,'compute-host-agent',$3,$4,$5,$6)`, host.Subject, tenant, host.HostID, host.ProviderID, host.ClusterScope, host.NodeUID)
	writerRepo := newRepo(writer)
	session, err := writerRepo.StartAuthenticatedHostSession(ctx, postgres.AuthenticatedHostSessionStartRequest{Subject: host.Subject, RequestID: "pool-http-start-" + suffix, TTL: 2 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if disposition, _, err := writerRepo.RecordAuthenticatedHostHeartbeat(ctx, postgres.AuthenticatedHostHeartbeatRequest{Subject: host.Subject, Epoch: session.Epoch, SessionID: session.SessionID, Sequence: 1, Digest: "sha256:" + strings.Repeat("a", 64)}); err != nil || disposition != hostidentity.Accept {
		t.Fatalf("restricted heartbeat: %s err=%v", disposition, err)
	}
	// The existing versioned graph uses deferred foreign keys. Provision it
	// atomically, exactly as the other joint integration test does.
	tx, err := admin.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	provision := func(statement string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	provision(`INSERT INTO public.compute_pool_revisions(tenant_id,pool_id,revision,spec,spec_digest,created_by)
	  VALUES($1,'pool-kind',1,'{"schema_version":1,"provider_refs":[],"accelerator_refs":[]}','sha256:'||repeat('a',64),'fixture')`, tenant)
	provision(`INSERT INTO public.compute_pools(tenant_id,pool_id,state,current_revision,version,created_by,updated_by,last_action,last_reason_code)
	  VALUES($1,'pool-kind','DRAFT',1,1,'fixture','fixture','CREATED','CREATED')`, tenant)
	provision(`UPDATE public.compute_pools SET state='ACTIVE',version=2,last_action='STATE_TRANSITIONED',last_reason_code='ACTIVATED' WHERE tenant_id=$1 AND pool_id='pool-kind'`, tenant)
	provision(`INSERT INTO public.compute_project_revisions(tenant_id,project_id,revision,spec,spec_digest,created_by)
	  VALUES($1,'project-kind',1,'{"schema_version":1,"pool_refs":[{"pool_id":"pool-kind","revision":1}]}','sha256:'||repeat('a',64),'fixture')`, tenant)
	provision(`INSERT INTO public.compute_project_pool_revision_refs(tenant_id,project_id,project_revision,pool_id,pool_revision) VALUES($1,'project-kind',1,'pool-kind',1)`, tenant)
	provision(`INSERT INTO public.compute_projects(tenant_id,project_id,state,current_revision,version,created_by,updated_by,last_action,last_reason_code)
	  VALUES($1,'project-kind','ACTIVE',1,1,'fixture','fixture','CREATED','CREATED')`, tenant)
	provision(`INSERT INTO public.compute_service_identities(spiffe_id,tenant_id,service_name) VALUES($1,$2,'pool-reader')`, subject, tenant)
	provision(`INSERT INTO public.compute_service_project_grants(spiffe_id,tenant_id,project_id,granted_by) VALUES($1,$2,'project-kind','fixture')`, subject, tenant)
	provision(`INSERT INTO public.compute_pool_provider_revision_routes(tenant_id,pool_id,pool_revision,provider_id,cluster_scope,cluster_uid,topology_revision) VALUES($1,'pool-kind',1,$2,$3,$4,1)`, tenant, pool.ProviderID, clusterScope, clusterUID)
	provision(`INSERT INTO public.compute_pool_read_grants(grant_id,subject,tenant_id,project_id,project_revision,pool_id,pool_revision,provider_id,model_id,gpu_id,shape_id,fabric_id,not_before,expires_at)
	  VALUES($1,$2,$3,'project-kind',1,'pool-kind',1,$4,'model-kind','gpu-kind','shape-kind','fabric-kind',clock_timestamp(),clock_timestamp()+interval '1 minute')`, grantID, subject, tenant, pool.ProviderID)
	authority, signed := pdtest.SignedPool(t, time.Now().Add(-time.Second), pool, nodeUID)
	for role, policy := range map[string]pd.SourcePolicy{"INVENTORY": authority.Policies.Inventory, "ALIASES": authority.Policies.Aliases, "HEALTH": authority.Policies.Health, "OCCUPANCY": authority.Policies.Occupancy} {
		provision(`INSERT INTO public.compute_pool_source_keys(tenant_id,project_id,pool_id,provider_id,cluster_uid,pool_revision,topology_revision,model_id,gpu_id,shape_id,fabric_id,source_role,key_id,adapter_id,public_key,valid_from,valid_until,maximum_age_seconds)
		 VALUES($1,'project-kind','pool-kind',$2,$3,1,1,'model-kind','gpu-kind','shape-kind','fabric-kind',$4,$5,$6,$7,$8,$9,60)`, tenant, pool.ProviderID, clusterUID, role, policy.KeyID, policy.AdapterID, []byte(policy.PublicKey), policy.ValidFrom, policy.ValidUntil)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// Pin the reader to the independently provisioned API, CA, cluster and
	// credentials. The inventory does not select any of these values.
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "token")
	setToken := func(source string) {
		t.Helper()
		raw, err := os.ReadFile(source)
		if err != nil || len(raw) == 0 {
			t.Fatal("fixture token unavailable")
		}
		if err := os.WriteFile(tokenPath+".new", raw, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tokenPath+".new", tokenPath); err != nil {
			t.Fatal(err)
		}
	}
	setToken(required("CCP_KIND_LEASE_TOKEN_FILE"))
	reader, err := kubeinventory.NewReader(kubeinventory.Config{
		APIServer: required("CCP_KIND_API_SERVER"), CAFile: required("CCP_KIND_CA_FILE"), TokenFile: tokenPath,
		ClusterID: clusterScope, TenantID: tenant, ProjectID: pool.Scope.Project, ResourceNames: []string{"nvidia.com/gpu"}, ObservationTTL: time.Minute, Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	auth, err := NewSPIFFEWorkloadAuthenticator("fixture", newRepo(identityDB))
	if err != nil {
		t.Fatal(err)
	}
	grants, err := postgres.NewPoolGrantReader(grantDB)
	if err != nil {
		t.Fatal(err)
	}
	resolve, err := postgres.NewPoolHostAuthorityResolver(grants, observer, reader, time.Minute, time.Minute, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "pool.json")
	raw, err := json.Marshal(signed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	file, err := pd.NewPoolEvidenceFile(path, pool)
	if err != nil {
		t.Fatal(err)
	}
	var reads atomic.Int32
	var revoke, revoked atomic.Bool
	handler, err := NewComputePoolReadHandler(ComputePoolReadDependencies{
		Authenticator: auth, Authorizer: grants, Binding: pool, Resolve: resolve, Now: time.Now, MaxWindow: 10 * time.Second,
		ReadEvidence: func(ctx context.Context, f pd.InventoryRevisionFence) (pd.InventoryPoolEvidence, error) {
			reads.Add(1)
			evidence, err := file.Read(ctx, f)
			if err != nil {
				return pd.InventoryPoolEvidence{}, err
			}
			if revoke.Load() && revoked.CompareAndSwap(false, true) {
				if _, err := admin.ExecContext(ctx, `UPDATE public.compute_host_identity_subject_grants SET revoked_at=clock_timestamp(),revocation_reason='KIND_POOL_HTTP' WHERE subject=$1`, host.Subject); err != nil {
					return pd.InventoryPoolEvidence{}, err
				}
			}
			return evidence, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	server, client := newProviderManagementTLSTestClient(t, handler, subject)
	get := func(s string, c *http.Client) (int, computePoolView) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s+computePoolReadPath, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if err != nil || resp.TLS == nil || resp.TLS.Version != tls.VersionTLS13 || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatal("expected mTLS 1.3, no-store, bounded response")
		}
		for _, private := range []string{nodeUID, host.HostID, subject, "physical-a", grantID, clusterUID} {
			if strings.Contains(string(b), private) {
				t.Fatal("response leaked private inventory or authorization identity")
			}
		}
		var view computePoolView
		if resp.StatusCode == 200 {
			if err := json.Unmarshal(b, &view); err != nil || view.Kind != "SIGNED_INVENTORY_DECLARATION_COVERAGE" || view.DeclaredDevices != 1 || view.DeclaredNonFree != 0 || view.PhysicalCapacityVerified || !time.Now().Before(view.ExpiresAt) {
				t.Fatalf("invalid advisory projection: %+v err=%v", view, err)
			}
		} else if strings.Contains(string(b), "declared_devices") || strings.Contains(string(b), "declared_free_") {
			t.Fatal("denial leaked inventory counts")
		}
		return resp.StatusCode, view
	}
	unknown, unknownClient := newProviderManagementTLSTestClient(t, handler, "spiffe://fixture/unregistered-"+suffix)
	if status, _ := get(unknown.URL, unknownClient); status != 401 || reads.Load() != 0 {
		t.Fatal("unknown mTLS identity reached evidence")
	}
	checkView := func(covered int) {
		t.Helper()
		// A real kubelet can renew its Lease between bracket reads. Retry
		// only verified source rejection, never authorization or wrong counts.
		for attempt := 0; attempt < 5; attempt++ {
			status, v := get(server.URL, client)
			if status == 200 {
				if v.DeclaredFreeOnCoveredHosts != covered || v.DeclaredFreeWithoutCoverage != 1-covered {
					t.Fatalf("unexpected coverage: %+v", v)
				}
				return
			}
			if status != 502 {
				t.Fatalf("unexpected HTTP %d", status)
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatal("fresh signed inventory and host authority did not corroborate")
	}
	// Reuse the actual mTLS and independently restricted readers for the
	// Host Inventory HTTP contract; no additional database grant is created.
	hostHandler, err := NewHostInventoryReadHandler(HostInventoryReadDependencies{
		Authenticator: auth, Authorizer: grants, Binding: pool, Resolve: resolve, Now: time.Now, MaxWindow: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	expectedHostBinding, err := pd.HostInventoryBindingDigest(pool, clusterScope)
	if err != nil {
		t.Fatal(err)
	}
	hostServer, hostClient := newProviderManagementTLSTestClient(t, hostHandler, subject)
	unknownHost, unknownHostClient := newProviderManagementTLSTestClient(t, hostHandler, "spiffe://fixture/unregistered-"+suffix)
	getHosts := func(s string, c *http.Client) (int, hostInventoryResponse) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s+hostInventoryReadPath, nil)
		if err != nil {
			t.Fatal(err)
		}
		// Caller-controlled metadata cannot select a different service binding.
		req.Header.Set(pd.HostInventoryBindingHeader, strings.Repeat("0", 64))
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
		if err != nil || len(body) > 65536 || resp.TLS == nil || resp.TLS.Version != tls.VersionTLS13 || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatal("expected bounded mTLS Host Inventory response")
		}
		for _, private := range []string{subject, host.Subject, grantID, session.SessionID, tenant} {
			if strings.Contains(string(body), private) {
				t.Fatal("Host Inventory leaked private authorization or session identity")
			}
		}
		bindings := resp.Header.Values(pd.HostInventoryBindingHeader)
		if resp.StatusCode == http.StatusOK {
			if len(bindings) != 1 || bindings[0] != expectedHostBinding {
				t.Fatal("successful Host Inventory response lacks the exact trusted binding")
			}
		} else if len(bindings) != 0 {
			t.Fatal("denied Host Inventory response published a binding")
		}
		var view hostInventoryResponse
		if resp.StatusCode == http.StatusOK {
			if err := json.Unmarshal(body, &view); err != nil || view.Kind != "AUTHORIZED_HOST_LIVENESS_EVIDENCE" || view.Items == nil || view.PhysicalGPUVerified || !time.Now().Before(view.ExpiresAt) {
				t.Fatalf("invalid Host Inventory projection: %+v err=%v", view, err)
			}
		} else if strings.Contains(string(body), host.HostID) || strings.Contains(string(body), nodeUID) || strings.Contains(string(body), `"items"`) {
			t.Fatal("Host Inventory denial leaked host evidence")
		}
		return resp.StatusCode, view
	}
	checkHosts := func(want int) {
		t.Helper()
		for attempt := 0; attempt < 5; attempt++ {
			status, view := getHosts(hostServer.URL, hostClient)
			if status == http.StatusOK {
				if len(view.Items) != want {
					t.Fatalf("Host Inventory count=%d want=%d", len(view.Items), want)
				}
				if want == 1 {
					item := view.Items[0]
					if item.HostID != host.HostID || item.ProviderID != pool.ProviderID || item.ClusterScope != clusterScope || item.NodeUID != nodeUID ||
						item.NodeResourceVersion == "" || item.LeaseUID == "" || item.LeaseResourceVersion == "" || item.LastRecordedAt.IsZero() ||
						item.LastRecordedAt.After(item.ObservedAt) || !item.ObservedAt.Before(item.ExpiresAt) || view.ExpiresAt.After(item.ExpiresAt) {
						t.Fatal("Host Inventory evidence differs from the authorized route or validity window")
					}
				}
				return
			}
			if status != http.StatusBadGateway {
				t.Fatalf("unexpected Host Inventory HTTP %d", status)
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatal("Host Inventory did not produce fresh evidence")
	}
	if status, _ := getHosts(unknownHost.URL, unknownHostClient); status != http.StatusUnauthorized {
		t.Fatal("unknown mTLS identity reached Host Inventory")
	}
	checkHosts(0)
	checkView(0) // enrollment alone does not grant project-level host coverage
	exec(`INSERT INTO public.compute_pool_grant_host_routes(grant_id,host_id,node_name) VALUES($1,$2,$3)`, grantID, host.HostID, nodeName)
	checkView(1)
	checkHosts(1)
	before := reads.Load()
	setToken(required("CCP_KIND_DENIED_TOKEN_FILE"))
	if status, _ := get(server.URL, client); status != 502 || reads.Load() != before {
		t.Fatal("missing Kubernetes permission reached signed evidence or returned cached coverage")
	}
	if status, _ := getHosts(hostServer.URL, hostClient); status != http.StatusBadGateway {
		t.Fatal("Host Inventory accepted denied Kubernetes credentials")
	}
	setToken(required("CCP_KIND_LEASE_TOKEN_FILE"))
	checkView(1)
	checkHosts(1)
	// Revoke the real durable host grant inside the evidence read, then
	// require the second full authority resolution to fence the response.
	revoke.Store(true)
	for attempt := 0; attempt < 5 && !revoked.Load(); attempt++ {
		if status, _ := get(server.URL, client); status != 502 {
			t.Fatalf("mid-request host revocation accepted: HTTP %d", status)
		}
		if !revoked.Load() {
			time.Sleep(200 * time.Millisecond)
		}
	}
	if !revoked.Load() {
		t.Fatal("did not reach mid-request revocation")
	}
	before = reads.Load()
	if status, _ := get(server.URL, client); status != 502 || reads.Load() != before {
		t.Fatal("revoked host reached evidence or returned cached counts")
	}
	if status, _ := getHosts(hostServer.URL, hostClient); status != http.StatusBadGateway {
		t.Fatal("Host Inventory returned revoked host evidence")
	}
	exec(`INSERT INTO public.compute_pool_grant_host_revocations(grant_id,host_id,reason) VALUES($1,$2,'fixture-revoke')`, grantID, host.HostID)
	checkView(0) // explicitly removed route cannot retain coverage
	checkHosts(0)
	t.Log("kind_host_inventory_http=PASS mtls=1.3 postgres=real kubelet=real unknown_identity=denied no_route=empty route=bound rbac=denied token_restore=bound host_revocation=denied route_revocation=empty physical_gpu=false")
	t.Log("kind_pool_http=PASS mtls=1.3 postgres=real api=https cluster_uid=pinned signed_file=real unknown_identity=denied no_route=uncovered route=covered rbac=denied token_restore=covered host_revocation=denied route_revocation=uncovered gpu_inventory=fixture physical_capacity=false")
}

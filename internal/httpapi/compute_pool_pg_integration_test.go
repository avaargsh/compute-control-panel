package httpapi

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/pdtest"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// TestComputePoolRestrictedLoginPostgres uses real mTLS, the existing identity
// directory, independent restricted database logins and the real HTTP handler.
// The signed GPU evidence and source policy are synthetic; no host coverage
// or physical capacity is asserted. The candidate is not deployed.
func TestComputePoolRestrictedLoginPostgres(t *testing.T) {
	dsn := os.Getenv("CCP_POOL_HTTP_CI_DSN")
	if dsn == "" {
		t.Skip("requires dedicated disposable pool HTTP database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Path != "/ccp_pool_http_ci" || u.Hostname() != "127.0.0.1" {
		t.Fatal("expected disposable loopback database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	open := func(dsn string) *sql.DB {
		t.Helper()
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if err := db.PingContext(ctx); err != nil {
			t.Fatal(err)
		}
		return db
	}
	admin := open(dsn)
	var database string
	if err := admin.QueryRowContext(ctx, "SELECT current_database()").Scan(&database); err != nil || database != "ccp_pool_http_ci" {
		t.Fatal("wrong database")
	}
	login := func(role string) *sql.DB {
		t.Helper()
		v := *u
		v.User = url.UserPassword(role, "pool-http-ci-only")
		db := open(v.String())
		var session, effective string
		if err := db.QueryRowContext(ctx, "SELECT session_user,current_user").Scan(&session, &effective); err != nil || session != role || effective != role {
			t.Fatal("independent login not established")
		}
		return db
	}
	identityDB := login("ccp_pool_http_identity_ci")
	grantDB := login("ccp_pool_http_reader_ci")
	for _, statement := range []string{
		"SELECT * FROM public.compute_pool_read_grants",
		"SELECT * FROM public.compute_service_identities",
		"UPDATE public.compute_pool_read_grants SET revoked_at=clock_timestamp() WHERE false",
		"TRUNCATE public.compute_pool_provider_revision_routes",
		"SET ROLE ccp_pool_grant_owner",
	} {
		if _, err := grantDB.ExecContext(ctx, statement); err == nil {
			t.Fatalf("restricted grant login permitted %q", statement)
		}
	}
	repo, err := postgres.NewRepository(identityDB)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := NewSPIFFEWorkloadAuthenticator("fixture", repo)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := postgres.NewPoolGrantReader(grantDB)
	if err != nil {
		t.Fatal(err)
	}
	binding := pd.InventoryPoolBinding{
		Scope:      pd.Scope{Tenant: "tenant-a", Project: "project-a", Pool: "pool-a", Model: "model-a", GPU: "gpu-a", Shape: "shape-a", Fabric: "fabric-a"},
		ProviderID: "pool-grant-fixture", ClusterUID: "uid-a",
	}
	fence := pd.InventoryRevisionFence{Scope: binding.Scope, ProviderID: binding.ProviderID, ClusterUID: binding.ClusterUID, PoolRevision: 2, TopologyRevision: 1}
	authority, evidence := pdtest.SignedPoolAtRevision(t, time.Now().Add(-time.Second), fence, "node-a")
	var reads atomic.Int32
	var revoke atomic.Bool
	h, err := NewComputePoolReadHandler(ComputePoolReadDependencies{
		Authenticator: auth, Authorizer: reader, Binding: binding, MaxWindow: 10 * time.Second,
		Resolve: func(ctx context.Context, grant pd.PoolGrantSnapshot) (pd.InventoryPoolHostAuthority, error) {
			if grant.Fence != fence || grant.GrantID != "grant-http" || grant.Subject != "spiffe://fixture/pool-reader" {
				return pd.InventoryPoolHostAuthority{}, pd.ErrUnproven
			}
			a := authority
			a.Revision = grant.GrantID
			a.ProviderVersion = grant.ProviderVersion
			a.ObservedAt = time.Now().UTC()
			return pd.InventoryPoolHostAuthority{Authority: a}, nil
		},
		ReadEvidence: func(ctx context.Context, f pd.InventoryRevisionFence) (pd.InventoryPoolEvidence, error) {
			if f != fence {
				return pd.InventoryPoolEvidence{}, pd.ErrUnproven
			}
			reads.Add(1)
			if revoke.Load() {
				if _, err := admin.ExecContext(ctx, "UPDATE public.compute_pool_read_grants SET revoked_at=clock_timestamp() WHERE grant_id='grant-http'"); err != nil {
					return pd.InventoryPoolEvidence{}, err
				}
			}
			return evidence, nil
		},
		Now: time.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	server, client := newProviderManagementTLSTestClient(t, h, "spiffe://fixture/pool-reader")
	request := func(want int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+computePoolReadPath, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, 8192))
		if err != nil || resp.StatusCode != want || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("status=%d expected=%d body=%s err=%v", resp.StatusCode, want, b, err)
		}
		if want != 200 && strings.Contains(string(b), "declared_devices") {
			t.Fatal("denied query leaked counts")
		}
		return string(b)
	}
	request(403)
	if reads.Load() != 0 {
		t.Fatal("Project membership reached evidence source")
	}
	if _, err := admin.ExecContext(ctx, `INSERT INTO public.compute_pool_read_grants(grant_id,subject,tenant_id,project_id,project_revision,pool_id,pool_revision,provider_id,model_id,gpu_id,shape_id,fabric_id,not_before,expires_at)
		VALUES('grant-http','spiffe://fixture/pool-reader','tenant-a','project-a',2,'pool-a',2,'pool-grant-fixture','model-a','gpu-a','shape-a','fabric-a',clock_timestamp()-interval '1 minute',clock_timestamp()+interval '1 minute')`); err != nil {
		t.Fatal(err)
	}
	body := request(200)
	if reads.Load() != 1 || !strings.Contains(body, `"declared_free_without_coverage":1`) || !strings.Contains(body, `"physical_capacity_verified":false`) {
		t.Fatalf("unexpected advisory result: %s", body)
	}
	revoke.Store(true)
	request(403)
	if reads.Load() != 2 {
		t.Fatal("expected mid-request revocation after evidence read")
	}
	request(403)
	if reads.Load() != 2 {
		t.Fatal("revoked grant reached evidence source")
	}
	t.Log("pool_http_restricted_login=PASS mtls=real postgres=real gpu_inventory=fixture host_coverage=none physical_capacity=false")
}

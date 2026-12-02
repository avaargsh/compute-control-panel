package httpapi

import (
	"context"
	"crypto/ed25519"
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
	"github.com/avaargsh/compute-control-panel/internal/pdtest"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// TestComputePoolRestrictedLoginPostgres uses real mTLS, the existing identity
// directory, independent restricted database logins and the real HTTP handler.
// Signed GPU evidence is synthetic, while signer policy is read from PostgreSQL; no host coverage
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
	// The deployment preflight is read-only and must reject accidental
	// privileged credentials and drift before an API can be mounted.
	checkPreflight := func(db *sql.DB, want bool) {
		t.Helper()
		err := postgres.CheckPoolReaderDeployment(ctx, db, "ccp_pool_http_reader_ci", false)
		if (err == nil) != want {
			t.Fatalf("deployment preflight want=%t err=%v", want, err)
		}
	}
	// Both credentials must satisfy their own boundary before mounting a
	// handler. Use committed grants so the actual login observes drift.
	checkPair := func(identity, grant *sql.DB, want bool) {
		t.Helper()
		err := postgres.CheckPoolReadDeployment(ctx, identity, grant, "ccp_pool_http_identity_ci", "ccp_pool_http_reader_ci", false)
		if (err == nil) != want {
			t.Fatalf("paired deployment preflight want=%t err=%v", want, err)
		}
	}
	checkPair(identityDB, grantDB, true)
	checkPair(admin, grantDB, false)
	checkPair(grantDB, identityDB, false)
	checkPair(grantDB, grantDB, false)
	for _, drift := range []struct {
		grant, restore string
	}{
		{"GRANT UPDATE(status) ON public.compute_service_project_grants TO ccp_pool_http_identity_ci",
			"REVOKE UPDATE(status) ON public.compute_service_project_grants FROM ccp_pool_http_identity_ci"},
		{"GRANT SELECT(status) ON public.compute_service_project_grants TO ccp_pool_http_identity_ci WITH GRANT OPTION",
			"REVOKE SELECT(status) ON public.compute_service_project_grants FROM ccp_pool_http_identity_ci"},
		{"GRANT SELECT ON public.compute_identity_directory_audit TO ccp_pool_http_identity_ci",
			"REVOKE SELECT ON public.compute_identity_directory_audit FROM ccp_pool_http_identity_ci"},
		{"GRANT EXECUTE ON FUNCTION public.compute_pool_read_authority(text,text,text,text,text,text,text,text,text,text) TO ccp_pool_http_identity_ci",
			"REVOKE EXECUTE ON FUNCTION public.compute_pool_read_authority(text,text,text,text,text,text,text,text,text,text) FROM ccp_pool_http_identity_ci"},
		{"GRANT ccp_pool_grant_reader TO ccp_pool_http_identity_ci WITH INHERIT TRUE, SET FALSE",
			"REVOKE ccp_pool_grant_reader FROM ccp_pool_http_identity_ci"},
		{"REVOKE SELECT ON public.compute_service_project_grants FROM ccp_pool_http_identity_ci",
			"GRANT SELECT ON public.compute_service_project_grants TO ccp_pool_http_identity_ci"},
	} {
		if _, err := admin.ExecContext(ctx, drift.grant); err != nil {
			t.Fatal(err)
		}
		checkPair(identityDB, grantDB, false)
		if _, err := admin.ExecContext(ctx, drift.restore); err != nil {
			t.Fatal(err)
		}
		checkPair(identityDB, grantDB, true)
	}
	t.Log("pool_identity_preflight=PASS postgres=real paired_logins=verified admin=denied swapped=denied reused=denied column_write=denied delegate=denied audit_read=denied pool_execute=denied membership=denied missing_read=denied restored=accepted")
	checkPreflight(grantDB, true)
	checkPreflight(admin, false)
	checkPreflight(identityDB, false)
	// Use committed changes in the disposable database so the independent
	// reader connection can see the drift. Restore before HTTP acceptance.
	if _, err := admin.ExecContext(ctx, "GRANT SELECT(key_id) ON public.compute_pool_source_keys TO ccp_pool_http_reader_ci"); err != nil {
		t.Fatal(err)
	}
	checkPreflight(grantDB, false)
	if _, err := admin.ExecContext(ctx, "REVOKE SELECT(key_id) ON public.compute_pool_source_keys FROM ccp_pool_http_reader_ci"); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.ExecContext(ctx, "GRANT EXECUTE ON FUNCTION public.compute_pool_read_authority(text,text,text,text,text,text,text,text,text,text) TO PUBLIC"); err != nil {
		t.Fatal(err)
	}
	checkPreflight(grantDB, false)
	if _, err := admin.ExecContext(ctx, "REVOKE EXECUTE ON FUNCTION public.compute_pool_read_authority(text,text,text,text,text,text,text,text,text,text) FROM PUBLIC"); err != nil {
		t.Fatal(err)
	}
	checkPreflight(grantDB, true)
	t.Log("pool_reader_preflight=PASS postgres=real admin=denied identity=denied column_drift=denied public_execute=denied restored=accepted")
	// A dedicated authority-function login must not get raw relation access,
	// even to unrelated or newly added tables. Use the real inherited group
	// and PUBLIC in addition to direct grants, then verify restoration.
	if _, err := admin.ExecContext(ctx, `
		CREATE TABLE public.ccp_pool_preflight_future_ci (payload text);
		CREATE VIEW public.ccp_pool_preflight_view_ci AS SELECT payload FROM public.ccp_pool_preflight_future_ci;
		CREATE SEQUENCE public.ccp_pool_preflight_sequence_ci;
	`); err != nil {
		t.Fatal(err)
	}
	checkPair(identityDB, grantDB, true)
	for _, drift := range []struct {
		name, grant, restore string
	}{
		{"audit_read", "GRANT SELECT ON public.compute_identity_directory_audit TO ccp_pool_http_reader_ci",
			"REVOKE SELECT ON public.compute_identity_directory_audit FROM ccp_pool_http_reader_ci"},
		{"future_table_write", "GRANT UPDATE ON public.ccp_pool_preflight_future_ci TO ccp_pool_http_reader_ci",
			"REVOKE UPDATE ON public.ccp_pool_preflight_future_ci FROM ccp_pool_http_reader_ci"},
		{"inherited_column", "GRANT SELECT(payload) ON public.ccp_pool_preflight_future_ci TO ccp_pool_grant_reader",
			"REVOKE SELECT(payload) ON public.ccp_pool_preflight_future_ci FROM ccp_pool_grant_reader"},
		{"public_view", "GRANT SELECT ON public.ccp_pool_preflight_view_ci TO PUBLIC",
			"REVOKE SELECT ON public.ccp_pool_preflight_view_ci FROM PUBLIC"},
		{"sequence", "GRANT USAGE ON SEQUENCE public.ccp_pool_preflight_sequence_ci TO ccp_pool_http_reader_ci",
			"REVOKE USAGE ON SEQUENCE public.ccp_pool_preflight_sequence_ci FROM ccp_pool_http_reader_ci"},
	} {
		t.Run("reader_"+drift.name, func(t *testing.T) {
			if _, err := admin.ExecContext(ctx, drift.grant); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if _, err := admin.ExecContext(ctx, drift.restore); err != nil {
					t.Fatal(err)
				}
			}()
			if err := postgres.CheckPoolReaderDeployment(ctx, grantDB, "ccp_pool_http_reader_ci", false); !errors.Is(err, postgres.ErrPoolGrantDenied) {
				t.Fatalf("unexpected preflight result for %s: %v", drift.name, err)
			}
			if err := postgres.CheckPoolReadDeployment(ctx, identityDB, grantDB, "ccp_pool_http_identity_ci", "ccp_pool_http_reader_ci", false); !errors.Is(err, postgres.ErrPoolGrantDenied) {
				t.Fatalf("unexpected paired preflight result for %s: %v", drift.name, err)
			}
		})
		checkPair(identityDB, grantDB, true)
	}
	if t.Failed() {
		return
	}
	t.Log("pool_reader_relation_drift=PASS postgres=real audit=denied future_table=denied inherited_column=denied public_view=denied sequence=denied restored=accepted")
	// Failed DML alone is not ACL evidence: a trigger or a constraint can
	// reject an operation even when the login was accidentally granted it.
	for _, db := range []*sql.DB{identityDB, grantDB} {
		for _, table := range []string{
			"public.compute_pool_read_grants",
			"public.compute_pool_provider_revision_routes",
			"public.compute_pool_source_keys",
			"public.compute_pool_source_revocations",
		} {
			var access bool
			err := db.QueryRowContext(ctx, `
				SELECT pg_catalog.has_table_privilege(current_user, $1, 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
				    OR pg_catalog.has_any_column_privilege(current_user, $1, 'SELECT,INSERT,UPDATE,REFERENCES')
			`, table).Scan(&access)
			if err != nil || access {
				t.Fatalf("restricted login table ACL %s: access=%v err=%v", table, access, err)
			}
		}
	}
	for _, fn := range []string{
		"public.compute_pool_read_authority(text,text,text,text,text,text,text,text,text,text)",
		"public.compute_pool_source_authority(text,text,text,text,text,text,text,text,text,text,text)",
	} {
		for _, check := range []struct {
			db   *sql.DB
			want bool
		}{{identityDB, false}, {grantDB, true}} {
			var access bool
			err := check.db.QueryRowContext(ctx, "SELECT pg_catalog.has_function_privilege(current_user, $1, 'EXECUTE')", fn).Scan(&access)
			if err != nil || access != check.want {
				t.Fatalf("restricted login function ACL %s: access=%v want=%v err=%v", fn, access, check.want, err)
			}
		}
	}
	for _, statement := range []string{
		"SELECT * FROM public.compute_pool_read_grants",
		"SELECT * FROM public.compute_service_identities",
		"SELECT * FROM public.compute_pool_source_keys",
		"INSERT INTO public.compute_pool_source_revocations DEFAULT VALUES",
		"UPDATE public.compute_pool_read_grants SET revoked_at=clock_timestamp() WHERE false",
		"TRUNCATE public.compute_pool_provider_revision_routes",
		"SET ROLE ccp_pool_grant_owner",
	} {
		_, err := grantDB.ExecContext(ctx, statement)
		var state interface{ SQLState() string }
		if !errors.As(err, &state) || state.SQLState() != "42501" {
			t.Fatalf("expected PostgreSQL insufficient_privilege for %q, got %v", statement, err)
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
	// Publish a complete fixture to a real local snapshot file. The handler
	// must open it afresh instead of retaining the last successful result.
	path := filepath.Join(t.TempDir(), "pool.json")
	source, err := pd.NewPoolEvidenceFile(path, binding)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	publish := func(data []byte) {
		t.Helper()
		tmp := path + ".new"
		if err := os.WriteFile(tmp, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
	}
	publish(raw)
	var reads atomic.Int32
	var revoke atomic.Bool
	var revokeSigner atomic.Bool
	h, err := NewComputePoolReadHandler(ComputePoolReadDependencies{
		Authenticator: auth, Authorizer: reader, Binding: binding, MaxWindow: 10 * time.Second,
		Resolve: func(ctx context.Context, grant pd.PoolGrantSnapshot) (pd.InventoryPoolHostAuthority, error) {
			a, err := reader.ReadPoolSourceAuthority(ctx, grant)
			return pd.InventoryPoolHostAuthority{Authority: a}, err
		},
		ReadEvidence: func(ctx context.Context, f pd.InventoryRevisionFence) (pd.InventoryPoolEvidence, error) {
			if f != fence {
				return pd.InventoryPoolEvidence{}, pd.ErrUnproven
			}
			reads.Add(1)
			loaded, err := source.Read(ctx, f)
			if err != nil {
				return pd.InventoryPoolEvidence{}, err
			}
			if revoke.Load() {
				if _, err := admin.ExecContext(ctx, "UPDATE public.compute_pool_read_grants SET revoked_at=clock_timestamp() WHERE grant_id='grant-http'"); err != nil {
					return pd.InventoryPoolEvidence{}, err
				}
			}
			if revokeSigner.Load() {
				if _, err := admin.ExecContext(ctx, "INSERT INTO public.compute_pool_source_revocations(signer_id,reason) SELECT signer_id,'fixture-revoke' FROM public.compute_pool_source_keys WHERE source_role='HEALTH' AND key_id<>'overlap-key'"); err != nil {
					return pd.InventoryPoolEvidence{}, err
				}
			}
			return loaded, nil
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
	// Active pool grant alone must not authorize keys from the evidence.
	request(502)
	if reads.Load() != 0 {
		t.Fatal("missing signer policy reached evidence source")
	}
	for role, policy := range map[string]pd.SourcePolicy{
		"INVENTORY": authority.Policies.Inventory,
		"ALIASES":   authority.Policies.Aliases,
		"HEALTH":    authority.Policies.Health,
		"OCCUPANCY": authority.Policies.Occupancy,
	} {
		if _, err := admin.ExecContext(ctx, `INSERT INTO public.compute_pool_source_keys
			(tenant_id,project_id,pool_id,provider_id,cluster_uid,pool_revision,topology_revision,model_id,gpu_id,shape_id,fabric_id,source_role,key_id,adapter_id,public_key,valid_from,valid_until,maximum_age_seconds)
			VALUES('tenant-a','project-a','pool-a','pool-grant-fixture','uid-a',2,1,'model-a','gpu-a','shape-a','fabric-a',$1,$2,$3,$4,$5,$6,60)`,
			role, policy.KeyID, policy.AdapterID, []byte(policy.PublicKey), policy.ValidFrom, policy.ValidUntil); err != nil {
			t.Fatal(err)
		}
	}
	// A second concurrently valid key for a role is ambiguous, not a
	// fallback or permission to select whichever key the evidence names.
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.ExecContext(ctx, `INSERT INTO public.compute_pool_source_keys
		(tenant_id,project_id,pool_id,provider_id,cluster_uid,pool_revision,topology_revision,model_id,gpu_id,shape_id,fabric_id,source_role,key_id,adapter_id,public_key,valid_from,valid_until,maximum_age_seconds)
		SELECT tenant_id,project_id,pool_id,provider_id,cluster_uid,pool_revision,topology_revision,model_id,gpu_id,shape_id,fabric_id,source_role,'overlap-key','overlap-adapter',$1,valid_from,valid_until,maximum_age_seconds FROM public.compute_pool_source_keys WHERE source_role='HEALTH'`, []byte(pub)); err != nil {
		t.Fatal(err)
	}
	request(502)
	if reads.Load() != 0 {
		t.Fatal("ambiguous signer policy reached evidence source")
	}
	if _, err := admin.ExecContext(ctx, "INSERT INTO public.compute_pool_source_revocations(signer_id,reason) SELECT signer_id,'fixture-overlap' FROM public.compute_pool_source_keys WHERE key_id='overlap-key'"); err != nil {
		t.Fatal(err)
	}
	body := request(200)
	if reads.Load() != 1 || !strings.Contains(body, `"declared_free_without_coverage":1`) || !strings.Contains(body, `"physical_capacity_verified":false`) {
		t.Fatalf("unexpected advisory result: %s", body)
	}
	// Each unsuccessful source read follows an already successful HTTP
	// request. It must never return that previous advisory view.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	request(502)
	publish([]byte("{}"))
	request(502)
	evidence.InventorySignature[0] ^= 1
	tampered, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	publish(tampered)
	request(502)
	publish(raw)
	request(200)
	if reads.Load() != 5 {
		t.Fatalf("expected one fresh open per authorized request, got %d", reads.Load())
	}
	revoke.Store(true)
	request(403)
	if reads.Load() != 6 {
		t.Fatal("expected mid-request revocation after evidence read")
	}
	request(403)
	if reads.Load() != 6 {
		t.Fatal("revoked grant reached evidence source")
	}
	revoke.Store(false)
	if _, err := admin.ExecContext(ctx, `INSERT INTO public.compute_pool_read_grants(grant_id,subject,tenant_id,project_id,project_revision,pool_id,pool_revision,provider_id,model_id,gpu_id,shape_id,fabric_id,not_before,expires_at)
		VALUES('grant-http-next','spiffe://fixture/pool-reader','tenant-a','project-a',2,'pool-a',2,'pool-grant-fixture','model-a','gpu-a','shape-a','fabric-a',clock_timestamp()-interval '1 minute',clock_timestamp()+interval '1 minute')`); err != nil {
		t.Fatal(err)
	}
	revokeSigner.Store(true)
	request(502)
	if reads.Load() != 7 {
		t.Fatal("expected signer revocation during evidence read")
	}
	request(502)
	if reads.Load() != 7 {
		t.Fatal("revoked signer reached evidence source")
	}
	t.Log("pool_http_acl_catalog=PASS postgres=real raw_table=denied column=denied function=isolated sqlstate=42501")
	t.Log("pool_http_file_source=PASS mtls=real postgres=real file=real missing=denied malformed=denied tamper=denied atomic_replace=accepted gpu_inventory=fixture")
	t.Log("pool_source_authority=PASS postgres=real missing=denied overlap=denied revocation=denied gpu_inventory=fixture")
	t.Log("pool_http_restricted_login=PASS mtls=real postgres=real gpu_inventory=fixture host_coverage=none physical_capacity=false")
}

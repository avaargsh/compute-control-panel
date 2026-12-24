package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/identity"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

func TestQuotaBindingCandidateRestrictedLogin(t *testing.T) {
	dsn := os.Getenv("CCP_QUOTA_BINDING_CI_DSN")
	if dsn == "" {
		t.Skip("requires disposable loopback candidate database and restricted login")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ccp_quota_ci" ||
		u.User == nil || u.User.Username() != "ccp_quota_ci_reader" {
		t.Fatal("expected disposable loopback candidate database and login")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var restricted bool
	if err := db.QueryRowContext(ctx, `
		SELECT session_user=current_user AND current_user='ccp_quota_ci_reader'
		  AND current_database()='ccp_quota_ci'
		  AND NOT pg_catalog.has_table_privilege(current_user,'public.compute_quota_bindings','SELECT,INSERT,UPDATE,DELETE,TRUNCATE')
		  AND NOT pg_catalog.pg_has_role(current_user,'ccp_quota_binding_owner','SET')
		  AND NOT pg_catalog.pg_has_role(current_user,'ccp_quota_binding_reader','SET')
		  AND pg_catalog.has_function_privilege(current_user,'public.compute_quota_binding_route(text,text,text,text,text,text)','EXECUTE')
		  AND NOT pg_catalog.has_function_privilege(current_user,'public.compute_pool_read_authority(text,text,text,text,text,text,text,text,text,text)','EXECUTE')
	`).Scan(&restricted); err != nil || !restricted {
		t.Fatalf("restricted login not established: %v", err)
	}
	p := identity.WorkloadPrincipal{TenantID: "tenant-a", Subject: "spiffe://fixture/pool-reader", Service: "pool-reader", ProjectIDs: []string{"project-a"}}
	scope := QuotaBindingScope{Tenant: "tenant-a", Project: "project-a", Pool: "pool-a", Provider: "pool-grant-fixture", WorkloadClass: "batch"}
	got, err := ReadQuotaBindingCandidate(ctx, db, p, scope)
	if err != nil || got.Scope != scope || got.PolicyRevision != 2 || got.PoolRevision != 2 ||
		got.ClusterUID != "uid-a" || got.Pin.ClusterNamespaceUID != "system-uid" ||
		got.Pin.Namespace != "tenant-a-ns" || got.Pin.NamespaceUID != "ns-uid" ||
		got.Pin.LocalQueueName != "tenant-a-queue" || got.Pin.LocalQueueUID != "lq-uid" ||
		got.Pin.ClusterQueueName != "cluster-queue" || got.Pin.ClusterQueueUID != "cq-uid" ||
		got.Pin.FlavorName != "gpu-flavor" || got.Pin.FlavorUID != "flavor-uid" {
		t.Fatalf("incorrect database route: %+v %v", got, err)
	}
	// The pins from the real restricted SQL connection drive the actual
	// existing ServiceAccount TLS read path. The server responses are fixture
	// data (not a real Kubernetes apiserver); no writes or admission occur.
	t.Run("database_pins_to_https_observer", func(t *testing.T) {
		var calls atomic.Int32
		var replaced atomic.Bool
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer quota-fixture-token" {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			meta := map[string]string{"resourceVersion": "opaque-rv"}
			obj := map[string]any{"metadata": meta}
			switch r.URL.Path {
			case "/api/v1/namespaces/kube-system":
				obj["apiVersion"], obj["kind"] = "v1", "Namespace"
				meta["name"], meta["uid"] = "kube-system", "system-uid"
				obj["status"] = map[string]string{"phase": "Active"}
			case "/api/v1/namespaces/tenant-a-ns":
				obj["apiVersion"], obj["kind"] = "v1", "Namespace"
				meta["name"], meta["uid"] = "tenant-a-ns", "ns-uid"
				obj["status"] = map[string]string{"phase": "Active"}
			case "/apis/kueue.x-k8s.io/v1beta1/namespaces/tenant-a-ns/localqueues/tenant-a-queue":
				obj["apiVersion"], obj["kind"] = "kueue.x-k8s.io/v1beta1", "LocalQueue"
				meta["namespace"], meta["name"], meta["uid"] = "tenant-a-ns", "tenant-a-queue", "lq-uid"
				obj["spec"] = map[string]string{"clusterQueue": "cluster-queue"}
				if replaced.Load() {
					meta["uid"] = "recreated-lq-uid"
				}
			case "/apis/kueue.x-k8s.io/v1beta1/clusterqueues/cluster-queue":
				obj["apiVersion"], obj["kind"] = "kueue.x-k8s.io/v1beta1", "ClusterQueue"
				meta["name"], meta["uid"] = "cluster-queue", "cq-uid"
				obj["spec"] = map[string]any{"resourceGroups": []any{map[string]any{"coveredResources": []string{"cpu"}, "flavors": []any{map[string]string{"name": "gpu-flavor"}}}}}
			case "/apis/kueue.x-k8s.io/v1beta1/resourceflavors/gpu-flavor":
				obj["apiVersion"], obj["kind"] = "kueue.x-k8s.io/v1beta1", "ResourceFlavor"
				meta["name"], meta["uid"] = "gpu-flavor", "flavor-uid"
			default:
				t.Errorf("unexpected endpoint %q", r.URL.Path)
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(obj); err != nil {
				t.Errorf("fixture encoding: %v", err)
			}
		}))
		defer srv.Close()
		dir := t.TempDir()
		ca, token := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "token")
		if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(token, []byte("quota-fixture-token"), 0600); err != nil {
			t.Fatal(err)
		}
		reader, err := provider.NewServiceAccountKubernetesObservationReader(srv.URL, ca, token)
		if err != nil {
			t.Fatal(err)
		}
		observed, err := reader.ObserveQueueRouteCandidate(ctx, got.Pin)
		if err != nil || observed.LocalQueue.UID != "lq-uid" || observed.ClusterQueue.UID != "cq-uid" || observed.ResourceFlavor.UID != "flavor-uid" || calls.Load() != 10 {
			t.Fatalf("database pin to TLS route: %+v %v calls=%d", observed, err, calls.Load())
		}
		replaced.Store(true)
		observed, err = reader.ObserveQueueRouteCandidate(ctx, got.Pin)
		if !errors.Is(err, provider.ErrInvalidKueueObservation) || observed != (provider.KueueQueueRouteObservation{}) {
			t.Fatalf("recreated queue accepted: %+v %v", observed, err)
		}
	})

	for _, name := range []string{"foreign tenant", "foreign subject", "wrong service", "missing project", "wrong class", "future binding", "expired binding", "cancelled context"} {
		t.Run(name, func(t *testing.T) {
			principal, req, callCtx := p, scope, ctx
			switch name {
			case "foreign tenant":
				principal.TenantID, req.Tenant = "tenant-b", "tenant-b"
			case "foreign subject":
				principal.Subject = "spiffe://fixture/foreign"
			case "wrong service":
				principal.Service = "untrusted"
			case "missing project":
				principal.ProjectIDs = nil
			case "wrong class":
				req.WorkloadClass = "unknown"
			case "future binding":
				req.WorkloadClass = "future"
			case "expired binding":
				req.WorkloadClass = "expired"
			case "cancelled context":
				c, stop := context.WithCancel(ctx)
				stop()
				callCtx = c
			}
			if v, err := ReadQuotaBindingCandidate(callCtx, db, principal, req); !errors.Is(err, ErrQuotaBindingUnavailable) || v != (QuotaBindingSnapshot{}) {
				t.Fatalf("unexpected mapping: %+v %v", v, err)
			}
		})
	}
	for _, q := range []string{
		"SELECT * FROM public.compute_quota_bindings",
		"UPDATE public.compute_quota_bindings SET revoked_at=clock_timestamp()",
		"SET ROLE ccp_quota_binding_owner",
		"SET ROLE ccp_quota_binding_reader",
	} {
		if _, err := db.ExecContext(ctx, q); err == nil {
			t.Fatalf("restricted login executed %q", q)
		}
	}
}

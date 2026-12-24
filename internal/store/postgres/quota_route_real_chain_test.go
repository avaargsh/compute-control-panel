package postgres

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/identity"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

func TestQuotaRouteRealChain(t *testing.T) {
	dsn := os.Getenv("CCP_QUOTA_REAL_CHAIN_DSN")
	if dsn == "" {
		t.Skip("requires isolated real PG and Kubernetes API")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ccp_quota_ci" ||
		u.User == nil || u.User.Username() != "ccp_quota_ci_reader" {
		t.Fatal("expected isolated reader login")
	}
	api, err := url.Parse(os.Getenv("CCP_REAL_ROUTE_API"))
	if err != nil || api.Scheme != "https" || api.Hostname() != "127.0.0.1" {
		t.Fatal("expected isolated TLS Kubernetes API")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	var restricted bool
	if err := db.QueryRowContext(ctx, `
        SELECT current_user=session_user AND current_user='ccp_quota_ci_reader'
          AND current_database()='ccp_quota_ci'
          AND NOT pg_catalog.has_table_privilege(current_user,'public.compute_quota_bindings','SELECT,INSERT,UPDATE,DELETE,TRUNCATE')
          AND NOT pg_catalog.pg_has_role(current_user,'ccp_quota_binding_owner','SET')
          AND NOT pg_catalog.pg_has_role(current_user,'ccp_quota_binding_reader','SET')
          AND pg_catalog.has_function_privilege(current_user,'public.compute_quota_binding_route(text,text,text,text,text,text)','EXECUTE')
          AND NOT pg_catalog.has_function_privilege(current_user,'public.compute_pool_read_authority(text,text,text,text,text,text,text,text,text,text)','EXECUTE')
    `).Scan(&restricted); err != nil || !restricted {
		t.Fatalf("reader boundary absent: %v", err)
	}
	reader, err := provider.NewServiceAccountKueueV1Beta2QueueCandidate(api.String(), os.Getenv("CCP_REAL_ROUTE_CA"), os.Getenv("CCP_REAL_ROUTE_TOKEN"))
	if err != nil {
		t.Fatal(err)
	}
	principal := identity.WorkloadPrincipal{TenantID: "tenant-a", Subject: "spiffe://fixture/pool-reader", Service: "pool-reader", ProjectIDs: []string{"project-a"}}
	scope := QuotaBindingScope{Tenant: "tenant-a", Project: "project-a", Pool: "pool-a", Provider: "pool-grant-fixture", WorkloadClass: "real-route"}
	expect := os.Getenv("CCP_REAL_CHAIN_EXPECT")
	if expect == "revoke-between" {
		// Admin DSN is allowed only in this isolated test; the candidate itself
		// receives exclusively the restricted reader connection.
		adminDSN := os.Getenv("CCP_QUOTA_REAL_CHAIN_ADMIN_DSN")
		a, err := url.Parse(adminDSN)
		if err != nil || a.Hostname() != "127.0.0.1" || a.Port() != u.Port() || a.Path != "/ccp_quota_ci" ||
			a.User == nil || a.User.Username() != "agent" {
			t.Fatal("expected independently provisioned disposable admin")
		}
		admin, err := sql.Open("pgx", adminDSN)
		if err != nil {
			t.Fatal(err)
		}
		defer admin.Close()
		scope.WorkloadClass = "real-revoke"
		reads := 0
		got, err := observeQuotaRouteCandidate(ctx, db, principal, scope, func(ctx context.Context, pin provider.KueueQueueRoutePin) (provider.KueueQueueRouteObservation, error) {
			reads++
			route, err := reader.ReadRouteCandidate(ctx, pin)
			if err != nil {
				t.Fatal("real API observation failed before revocation: ", err)
			}
			res, err := admin.ExecContext(ctx, "UPDATE public.compute_quota_bindings SET revoked_at=clock_timestamp() WHERE tenant_id='tenant-a' AND project_id='project-a' AND workload_class='real-revoke'")
			if err != nil {
				t.Fatal(err)
			}
			n, err := res.RowsAffected()
			if err != nil || n != 1 {
				t.Fatalf("expected one revoked binding: %d %v", n, err)
			}
			return route, nil
		})
		if reads != 1 || !errors.Is(err, ErrQuotaBindingUnavailable) || got != (QuotaRouteCandidateObservation{}) {
			t.Fatalf("revocation after real API was not rejected: %d %+v %v", reads, got, err)
		}
		// A previously revoked binding must not reach the API at all.
		if v, err := observeQuotaRouteCandidate(ctx, db, principal, scope, func(context.Context, provider.KueueQueueRoutePin) (provider.KueueQueueRouteObservation, error) {
			t.Fatal("revoked binding reached API")
			return provider.KueueQueueRouteObservation{}, nil
		}); !errors.Is(err, ErrQuotaBindingUnavailable) || v != (QuotaRouteCandidateObservation{}) {
			t.Fatalf("revoked mapping was accepted: %+v %v", v, err)
		}
		return
	}
	got, err := ObserveQuotaRouteCandidate(ctx, db, principal, scope, reader)
	switch expect {
	case "pass":
		// Environment UIDs are independent administrator observations used
		// only as assertions. No route pin is accepted as a caller argument.
		p := got.Policy.Pin
		if err != nil || got.Policy.ClusterUID != "uid-a" || p.ClusterNamespaceUID == got.Policy.ClusterUID ||
			p.ClusterNamespaceUID != os.Getenv("CCP_REAL_ROUTE_ANCHOR") ||
			p.NamespaceUID != os.Getenv("CCP_REAL_ROUTE_NS") || p.LocalQueueUID != os.Getenv("CCP_REAL_ROUTE_LQ") ||
			p.ClusterQueueUID != os.Getenv("CCP_REAL_ROUTE_CQ") || p.FlavorUID != os.Getenv("CCP_REAL_ROUTE_FLAVOR") ||
			got.Route.ResourceFlavor.UID != p.FlavorUID || got.Route.LocalQueue.UID != p.LocalQueueUID ||
			got.Route.ClusterQueue.UID != p.ClusterQueueUID || got.Route.Namespace.UID != p.NamespaceUID ||
			got.Route.ClusterAnchor.UID != p.ClusterNamespaceUID {
			t.Fatalf("exact joined read failed: %+v %v", got, err)
		}
	case "deny":
		if !errors.Is(err, ErrQuotaBindingUnavailable) || got != (QuotaRouteCandidateObservation{}) {
			t.Fatalf("joined mismatch accepted: %+v %v", got, err)
		}
	default:
		t.Fatal("explicit expected result required")
	}
	t.Log("actual restricted PG read → actual restricted SA TLS API → fresh PG recheck; no effect authority")
}

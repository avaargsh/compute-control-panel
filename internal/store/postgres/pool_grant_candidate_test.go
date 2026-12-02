package postgres

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/identity"
	"github.com/avaargsh/compute-control-panel/internal/pgtest"
)

func TestPoolGrantCandidateReaderPostgres(t *testing.T) {
	db := openIntegrationDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, release, err := pgtest.LockCatalogConn(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(statement string) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{
		"../../../migrations/candidates/versioned_compute_resources.sql",
		"../../../migrations/candidates/compute_pool_roles.sql",
		"../../../migrations/candidates/compute_pool_read_grants.sql",
		"../../../migrations/tests/fixtures/versioned_pool_grant_seed.sql",
	} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		exec(string(body))
	}
	binding := pd.InventoryPoolBinding{
		Scope:      pd.Scope{Tenant: "tenant-a", Project: "project-a", Pool: "pool-a", Model: "model-a", GPU: "gpu-a", Shape: "shape-a", Fabric: "fabric-a"},
		ProviderID: "pool-grant-fixture", ClusterUID: "uid-a",
	}
	principal := identity.WorkloadPrincipal{TenantID: "tenant-a", Subject: "spiffe://fixture/pool-reader", Service: "pool-reader", ProjectIDs: []string{"project-a"}}
	reader := &PoolGrantReader{db: tx}
	deny := func(p identity.WorkloadPrincipal, b pd.InventoryPoolBinding) {
		t.Helper()
		if got, err := reader.Read(ctx, p, b); !errors.Is(err, ErrPoolGrantDenied) || got != (PoolGrantSnapshot{}) {
			t.Fatalf("expected fail-closed grant read: %+v err=%v", got, err)
		}
	}
	exec("SET LOCAL ROLE ccp_pool_grant_reader")
	deny(principal, binding)
	exec("RESET ROLE")
	exec(`INSERT INTO public.compute_pool_read_grants(grant_id,subject,tenant_id,project_id,project_revision,pool_id,pool_revision,provider_id,model_id,gpu_id,shape_id,fabric_id,not_before,expires_at)
VALUES('grant-a','spiffe://fixture/pool-reader','tenant-a','project-a',2,'pool-a',2,'pool-grant-fixture','model-a','gpu-a','shape-a','fabric-a',clock_timestamp()-interval '1 minute',clock_timestamp()+interval '10 minutes');`)
	exec("SET LOCAL ROLE ccp_pool_grant_reader")
	got, err := reader.Read(ctx, principal, binding)
	if err != nil || got.GrantID != "grant-a" || got.ProjectVersion != 2 || got.PoolVersion != 3 ||
		got.ProviderVersion != 1 || got.Fence.Scope != binding.Scope || got.Fence.PoolRevision != 2 ||
		got.Fence.TopologyRevision != 1 || got.ClusterScope != "scope-a" || !got.ObservedAt.Before(got.ExpiresAt) {
		t.Fatalf("exact scope grant read: %+v err=%v", got, err)
	}
	if err := reader.AuthorizeComputePoolRead(ctx, principal, binding); err != nil {
		t.Fatal(err)
	}
	foreign := principal
	foreign.Service = "other-service"
	deny(foreign, binding)
	foreign = principal
	foreign.ProjectIDs = nil
	deny(foreign, binding)
	wrong := binding
	wrong.ClusterUID = "foreign"
	deny(principal, wrong)
	exec("RESET ROLE")
	// The authoritative directory and Provider lifecycle must be consulted
	// again even if the caller still holds a previously resolved principal.
	exec("SAVEPOINT directory_revoke")
	exec("UPDATE public.compute_service_project_grants SET status='REVOKED' WHERE spiffe_id='spiffe://fixture/pool-reader'")
	exec("SET LOCAL ROLE ccp_pool_grant_reader")
	deny(principal, binding)
	exec("ROLLBACK TO SAVEPOINT directory_revoke")
	exec("SAVEPOINT provider_drain")
	exec("UPDATE public.compute_providers SET state='DRAINING',version=2,last_reason_code='MAINTENANCE',updated_at=clock_timestamp() WHERE provider_id='pool-grant-fixture'")
	exec("SET LOCAL ROLE ccp_pool_grant_reader")
	deny(principal, binding)
	exec("ROLLBACK TO SAVEPOINT provider_drain")
	exec("UPDATE public.compute_pool_read_grants SET revoked_at=clock_timestamp() WHERE grant_id='grant-a'")
	exec("SET LOCAL ROLE ccp_pool_grant_reader")
	deny(principal, binding)
	t.Log("pool_grant_go_reader=PASS postgres=real schema=rolled_back production_grant=false")
}

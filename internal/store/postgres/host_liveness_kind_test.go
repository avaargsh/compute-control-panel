package postgres

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/kubeinventory"
)

// TestKindHostLivenessPostgres is disposable L2 acceptance, not GPU evidence.
// Only the test fixture uses administrative database credentials; the host
// writes use the existing restricted writer and Lease reads use real RBAC.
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
	observe := func(reader boundNodeLeaseReader) (hostidentity.HostLiveness, error) {
		return repo.observeHostLiveness(ctx, tenant, binding, "project-kind", nodeName, reader, time.Minute, time.Minute, 10*time.Second)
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
	denied := makeReader(required("CCP_KIND_DENIED_TOKEN_FILE"))
	if got, err := observe(denied); !errors.Is(err, kubeinventory.ErrForbidden) || got.Corroborated || !got.ExpiresAt.IsZero() {
		t.Fatalf("unprivileged Kubernetes identity accepted: %+v err=%v", got, err)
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
	t.Log("verified real PostgreSQL + UID-bound Kubernetes Lease L2; no physical GPU evidence")
}

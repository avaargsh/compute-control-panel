package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

func TestHostSessionFreshnessPostgres(t *testing.T) {
	admin := openIntegrationDB(t)
	repo, binding := hostSessionFixture(t, admin)
	writer, err := hostSessionWriterDB(t)
	if err != nil {
		t.Fatal(err)
	}
	writerRepo, err := NewRepository(writer)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tenant := "tenant-freshness-" + randomSuffix(t)
	provisionHostSessionSubjectGrant(t, admin, binding, tenant)
	read := func(want hostidentity.HeartbeatFreshnessState, reason string, epoch int64) hostHeartbeatObservation {
		t.Helper()
		got, err := repo.readHostHeartbeatFreshness(ctx, tenant, binding, time.Minute)
		if err != nil || got.Freshness.State != want || got.Freshness.ReasonCode != reason || got.Epoch != epoch || got.ObservedAt.IsZero() {
			t.Fatalf("freshness=%+v err=%v; want %s %s epoch=%d", got, err, want, reason, epoch)
		}
		return got
	}
	read(hostidentity.HeartbeatUnknown, "HOST_SESSION_MISSING", 0)
	if got, err := writerRepo.readHostHeartbeatFreshness(ctx, tenant, binding, time.Minute); err == nil || got != (hostHeartbeatObservation{}) {
		t.Fatalf("session writer gained direct observation access: %+v err=%v", got, err)
	}
	first, err := writerRepo.StartAuthenticatedHostSession(ctx, AuthenticatedHostSessionStartRequest{
		Subject: binding.Subject, ExpectedEpoch: 0, RequestID: "freshness-first-" + randomSuffix(t), TTL: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	read(hostidentity.HeartbeatUnknown, "HOST_HEARTBEAT_MISSING", first.Epoch)
	h := AuthenticatedHostHeartbeatRequest{
		Subject: binding.Subject, Epoch: first.Epoch, SessionID: first.SessionID,
		Sequence: 1, Digest: "sha256:" + strings.Repeat("a", 64),
	}
	disposition, recorded, err := writerRepo.RecordAuthenticatedHostHeartbeat(ctx, h)
	if err != nil || disposition != hostidentity.Accept {
		t.Fatalf("heartbeat=%s err=%v", disposition, err)
	}
	fresh := read(hostidentity.HeartbeatFresh, "", first.Epoch)
	if fresh.Sequence != h.Sequence || !fresh.LastRecordedAt.Equal(recorded) || !fresh.Freshness.ExpiresAt.Equal(first.ExpiresAt) {
		t.Fatalf("freshness not bounded by session: %+v", fresh)
	}
	disposition, replayed, err := writerRepo.RecordAuthenticatedHostHeartbeat(ctx, h)
	if err != nil || disposition != hostidentity.Replay || !replayed.Equal(recorded) {
		t.Fatalf("replay=%s at=%v err=%v", disposition, replayed, err)
	}
	again := read(hostidentity.HeartbeatFresh, "", first.Epoch)
	if again.Sequence != fresh.Sequence || !again.LastRecordedAt.Equal(fresh.LastRecordedAt) || !again.Freshness.ExpiresAt.Equal(fresh.Freshness.ExpiresAt) {
		t.Fatal("exact replay changed receipt freshness")
	}
	for _, scope := range []struct {
		tenant  string
		binding hostidentity.Binding
	}{
		{tenant: tenant + "-foreign", binding: binding},
		{tenant: tenant, binding: hostidentity.Binding{HostID: binding.HostID, ProviderID: binding.ProviderID, ClusterScope: binding.ClusterScope, NodeUID: "successor", Subject: binding.Subject}},
	} {
		got, err := repo.readHostHeartbeatFreshness(ctx, scope.tenant, scope.binding, time.Minute)
		if !errors.Is(err, ErrHostSessionUnauthorized) || got != (hostHeartbeatObservation{}) {
			t.Fatalf("foreign scope returned data: %+v err=%v", got, err)
		}
	}
	// Wait on the server clock, not on an assumed client/DB clock offset.
	for {
		var now time.Time
		if err := admin.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
			t.Fatal(err)
		}
		if !now.Before(first.ExpiresAt) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
	read(hostidentity.HeartbeatStale, "HOST_SESSION_EXPIRED", first.Epoch)
	second, err := writerRepo.StartAuthenticatedHostSession(ctx, AuthenticatedHostSessionStartRequest{
		Subject: binding.Subject, ExpectedEpoch: first.Epoch, RequestID: "freshness-second-" + randomSuffix(t), TTL: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := read(hostidentity.HeartbeatUnknown, "HOST_HEARTBEAT_MISSING", second.Epoch)
	if got.Sequence != 0 || !got.LastRecordedAt.IsZero() {
		t.Fatal("new epoch borrowed old heartbeat")
	}
	h.Epoch, h.SessionID = second.Epoch, second.SessionID
	if disposition, _, err := writerRepo.RecordAuthenticatedHostHeartbeat(ctx, h); err != nil || disposition != hostidentity.Accept {
		t.Fatalf("successor heartbeat=%s err=%v", disposition, err)
	}
	leaseCalls := 0
	leaseReader := testBoundLeaseReader(func(ctx context.Context, scope hostidentity.ObservationScope, projects []string, nodeName string, _ time.Duration) (hostidentity.NodeLeaseEvidence, error) {
		leaseCalls++
		if scope.TenantID != tenant || scope.HostID != binding.HostID || scope.ProviderID != binding.ProviderID ||
			scope.ClusterScope != binding.ClusterScope || scope.NodeUID != binding.NodeUID ||
			len(projects) != 1 || projects[0] != "project-a" || nodeName != "worker-a" {
			t.Fatalf("unexpected route: %+v projects=%v node=%s", scope, projects, nodeName)
		}
		var observed time.Time
		if err := admin.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&observed); err != nil {
			return hostidentity.NodeLeaseEvidence{}, err
		}
		return hostidentity.NodeLeaseEvidence{
			Scope: scope, ObservedAt: observed, ExpiresAt: observed.Add(5 * time.Second),
			NodeResourceVersion: "100", LeaseUID: "test-lease", LeaseResourceVersion: "101", Fresh: true,
		}, nil
	})
	live, err := repo.observeHostLiveness(ctx, tenant, binding, "project-a", "worker-a", leaseReader, time.Minute, time.Minute, 10*time.Second)
	if err != nil || !live.Corroborated || leaseCalls != 1 {
		t.Fatalf("joint observation=%+v err=%v lease calls=%d", live, err, leaseCalls)
	}
	changedReader := testBoundLeaseReader(func(ctx context.Context, scope hostidentity.ObservationScope, projects []string, nodeName string, age time.Duration) (hostidentity.NodeLeaseEvidence, error) {
		h.Sequence++
		if disposition, _, err := writerRepo.RecordAuthenticatedHostHeartbeat(ctx, h); err != nil || disposition != hostidentity.Accept {
			t.Fatalf("interleaved heartbeat=%s err=%v", disposition, err)
		}
		return leaseReader.ObserveBoundNodeLease(ctx, scope, projects, nodeName, age)
	})
	live, err = repo.observeHostLiveness(ctx, tenant, binding, "project-a", "worker-a", changedReader, time.Minute, time.Minute, 10*time.Second)
	if err != nil || live.Corroborated || live.ReasonCode != "HOST_SESSION_CHANGED_DURING_READ" || !live.ExpiresAt.IsZero() {
		t.Fatalf("interleaved durable heartbeat accepted: %+v err=%v", live, err)
	}
	if _, err := repo.BeginProviderDrain(ctx, binding.ProviderID, 1, "FRESHNESS_TEST"); err != nil {
		t.Fatal(err)
	}
	if got, err := repo.readHostHeartbeatFreshness(ctx, tenant, binding, time.Minute); !errors.Is(err, ErrHostSessionUnauthorized) || got != (hostHeartbeatObservation{}) {
		t.Fatalf("draining provider returned data: %+v err=%v", got, err)
	}

	if live, err := repo.observeHostLiveness(ctx, tenant, binding, "project-a", "worker-a", leaseReader, time.Minute, time.Minute, 10*time.Second); !errors.Is(err, ErrHostSessionUnauthorized) || live.Corroborated || leaseCalls != 2 {
		t.Fatalf("draining host reached lease reader: %+v err=%v calls=%d", live, err, leaseCalls)
	}

	_, other := hostSessionFixture(t, admin)
	provisionHostSessionSubjectGrant(t, admin, other, tenant)
	if _, err := admin.ExecContext(ctx, "UPDATE public.compute_host_identity_subject_grants SET revoked_at=pg_catalog.clock_timestamp(), revocation_reason='FRESHNESS_TEST' WHERE subject=$1", other.Subject); err != nil {
		t.Fatal(err)
	}
	if got, err := repo.readHostHeartbeatFreshness(ctx, tenant, other, time.Minute); !errors.Is(err, ErrHostSessionUnauthorized) || got != (hostHeartbeatObservation{}) {
		t.Fatalf("revoked grant returned data: %+v err=%v", got, err)
	}
}

type testBoundLeaseReader func(context.Context, hostidentity.ObservationScope, []string, string, time.Duration) (hostidentity.NodeLeaseEvidence, error)

func (f testBoundLeaseReader) ObserveBoundNodeLease(ctx context.Context, scope hostidentity.ObservationScope, projects []string, nodeName string, age time.Duration) (hostidentity.NodeLeaseEvidence, error) {
	return f(ctx, scope, projects, nodeName, age)
}

package hostidentity

import (
	"testing"
	"time"
)

func TestCorrelateHostLiveness(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	scope := ObservationScope{TenantID: "tenant-a", HostID: "host-a", ProviderID: "provider-a", ClusterScope: "cluster-a", NodeUID: "uid-a"}
	heartbeat := HeartbeatObservation{
		Scope: scope, Epoch: 2, Sequence: 7, ObservedAt: now.Add(-time.Second), LastRecordedAt: now.Add(-2 * time.Second),
		Freshness: HeartbeatFreshness{State: HeartbeatFresh, ExpiresAt: now.Add(10 * time.Second)},
	}
	lease := NodeLeaseEvidence{
		Scope: scope, ObservedAt: now.Add(-time.Second), ExpiresAt: now.Add(5 * time.Second),
		NodeResourceVersion: "100", LeaseUID: "lease-a", LeaseResourceVersion: "101", Fresh: true,
	}
	for _, tc := range []struct {
		name   string
		mutate func(*HeartbeatObservation, *NodeLeaseEvidence, *time.Time)
		want   bool
	}{
		{name: "both fresh", want: true},
		{name: "foreign tenant", mutate: func(h *HeartbeatObservation, _ *NodeLeaseEvidence, _ *time.Time) {
			h.Scope.TenantID = "foreign"
		}},
		{name: "successor node", mutate: func(_ *HeartbeatObservation, l *NodeLeaseEvidence, _ *time.Time) {
			l.Scope.NodeUID = "successor"
		}},
		{name: "other cluster", mutate: func(_ *HeartbeatObservation, l *NodeLeaseEvidence, _ *time.Time) {
			l.Scope.ClusterScope = "foreign"
		}},
		{name: "stale heartbeat", mutate: func(h *HeartbeatObservation, _ *NodeLeaseEvidence, _ *time.Time) {
			h.Freshness.State = HeartbeatStale
		}},
		{name: "missing lease", mutate: func(_ *HeartbeatObservation, l *NodeLeaseEvidence, _ *time.Time) {
			l.Fresh = false
		}},
		{name: "expired at boundary", mutate: func(_ *HeartbeatObservation, l *NodeLeaseEvidence, n *time.Time) {
			*n = l.ExpiresAt
		}},
		{name: "future source observation", mutate: func(h *HeartbeatObservation, _ *NodeLeaseEvidence, n *time.Time) {
			h.ObservedAt = n.Add(time.Nanosecond)
		}},
		{name: "old cached observation", mutate: func(_ *HeartbeatObservation, l *NodeLeaseEvidence, n *time.Time) {
			l.ObservedAt = n.Add(-time.Minute)
		}},
		{name: "missing lease revision", mutate: func(_ *HeartbeatObservation, l *NodeLeaseEvidence, _ *time.Time) {
			l.LeaseResourceVersion = ""
		}},
		{name: "missing receipt sequence", mutate: func(h *HeartbeatObservation, _ *NodeLeaseEvidence, _ *time.Time) {
			h.Sequence = 0
		}},
		{name: "invalid heartbeat epoch", mutate: func(h *HeartbeatObservation, _ *NodeLeaseEvidence, _ *time.Time) {
			h.Epoch = 0
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, l, n := heartbeat, lease, now
			if tc.mutate != nil {
				tc.mutate(&h, &l, &n)
			}
			got := CorrelateHostLiveness(scope, h, l, n, 20*time.Second)
			if got.Corroborated != tc.want {
				t.Fatalf("liveness=%+v want=%t", got, tc.want)
			}
			if tc.want && !got.ExpiresAt.Equal(lease.ExpiresAt) {
				t.Fatalf("joint validity outlived shortest source: %+v", got)
			}
			if !tc.want && (!got.ExpiresAt.IsZero() || got.ReasonCode == "") {
				t.Fatalf("uncorroborated result retained validity: %+v", got)
			}
		})
	}
}

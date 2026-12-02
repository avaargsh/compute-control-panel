package hostidentity

import (
	"strings"
	"testing"
	"time"
)

func TestAssessHeartbeatFreshness(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	binding := Binding{HostID: "host-a", ProviderID: "provider-a", ClusterScope: "cluster-a", NodeUID: "node-a", Subject: "spiffe://ccp.example/host/a"}
	current := SessionFence{Binding: binding, Epoch: 3, SessionID: "hs_a", LastSequence: 7, LastDigest: "sha256:" + strings.Repeat("a", 64), IssuedAt: now.Add(-time.Minute), LastRecordedAt: now.Add(-5 * time.Second), ExpiresAt: now.Add(time.Minute)}
	for _, tc := range []struct {
		name   string
		mutate func(*Binding, *SessionFence, *time.Time, *time.Duration)
		state  HeartbeatFreshnessState
		reason string
		expiry time.Time
	}{
		{name: "fresh", state: HeartbeatFresh, expiry: now.Add(15 * time.Second)},
		{name: "session bounds freshness", mutate: func(_ *Binding, s *SessionFence, _ *time.Time, _ *time.Duration) {
			s.ExpiresAt = now.Add(time.Second)
		}, state: HeartbeatFresh, expiry: now.Add(time.Second)},
		{name: "heartbeat boundary", mutate: func(_ *Binding, _ *SessionFence, n *time.Time, _ *time.Duration) {
			*n = now.Add(15 * time.Second)
		}, state: HeartbeatStale, reason: "HOST_HEARTBEAT_STALE", expiry: now.Add(15 * time.Second)},
		{name: "session boundary", mutate: func(_ *Binding, s *SessionFence, _ *time.Time, _ *time.Duration) {
			s.ExpiresAt = now
		}, state: HeartbeatStale, reason: "HOST_SESSION_EXPIRED", expiry: now},
		{name: "no receipt", mutate: func(_ *Binding, s *SessionFence, _ *time.Time, _ *time.Duration) {
			s.LastSequence = 0
			s.LastDigest = ""
			s.LastRecordedAt = time.Time{}
		}, state: HeartbeatUnknown, reason: "HOST_HEARTBEAT_MISSING"},
		{name: "foreign binding", mutate: func(b *Binding, _ *SessionFence, _ *time.Time, _ *time.Duration) {
			b.NodeUID = "node-successor"
		}, state: HeartbeatUnknown, reason: "HOST_SESSION_INVALID"},
		{name: "clock rollback", mutate: func(_ *Binding, s *SessionFence, n *time.Time, _ *time.Duration) {
			*n = s.LastRecordedAt.Add(-time.Nanosecond)
		}, state: HeartbeatUnknown, reason: "HOST_SESSION_INVALID"},
		{name: "receipt outside session", mutate: func(_ *Binding, s *SessionFence, n *time.Time, _ *time.Duration) {
			s.LastRecordedAt = s.ExpiresAt
			*n = s.ExpiresAt.Add(time.Second)
		}, state: HeartbeatUnknown, reason: "HOST_SESSION_INVALID"},
		{name: "bad digest", mutate: func(_ *Binding, s *SessionFence, _ *time.Time, _ *time.Duration) {
			s.LastDigest = ""
		}, state: HeartbeatUnknown, reason: "HOST_SESSION_INVALID"},
		{name: "invalid policy", mutate: func(_ *Binding, _ *SessionFence, _ *time.Time, age *time.Duration) {
			*age = 0
		}, state: HeartbeatUnknown, reason: "HOST_HEARTBEAT_POLICY_INVALID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, s, n, age := binding, current, now, 20*time.Second
			if tc.mutate != nil {
				tc.mutate(&b, &s, &n, &age)
			}
			before := s
			got := AssessHeartbeatFreshness(b, s, n, age)
			if got.State != tc.state || got.ReasonCode != tc.reason || !got.ExpiresAt.Equal(tc.expiry) {
				t.Fatalf("freshness=%+v; want %s %s %v", got, tc.state, tc.reason, tc.expiry)
			}
			if s != before {
				t.Fatal("freshness evaluation changed persisted fence")
			}
		})
	}
}

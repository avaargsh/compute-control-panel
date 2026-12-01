package hostidentity

import (
	"strings"
	"testing"
	"time"
)

func TestAssessReceiptFreshness(t *testing.T) {
	now := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)
	binding := Binding{HostID: "h", ProviderID: "p", ClusterScope: "c", NodeUID: "n", Subject: "spiffe://ccp.example/host/h"}
	fence := SessionFence{
		Binding: binding, Epoch: 1, SessionID: "hs_a", LastSequence: 2,
		LastDigest: "sha256:" + strings.Repeat("a", 64), IssuedAt: now.Add(-time.Minute),
		LastRecordedAt: now.Add(-time.Second), ExpiresAt: now.Add(time.Minute),
	}
	for _, age := range []time.Duration{time.Second, 5 * time.Second, time.Hour, 0} {
		got := AssessReceiptFreshness(fence.Epoch, fence.LastSequence, fence.IssuedAt, fence.ExpiresAt, fence.LastRecordedAt, now, age)
		want := AssessHeartbeatFreshness(binding, fence, now, age)
		if got != want {
			t.Fatalf("projection mismatch: sanitized=%+v full=%+v", got, want)
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*SessionFence)
		reason string
	}{
		{name: "no receipt", reason: "HOST_HEARTBEAT_MISSING", mutate: func(s *SessionFence) {
			s.LastSequence = 0
			s.LastRecordedAt = time.Time{}
		}},
		{name: "future receipt", reason: "HOST_SESSION_INVALID", mutate: func(s *SessionFence) {
			s.LastRecordedAt = now.Add(time.Nanosecond)
		}},
		{name: "receipt at expiry", reason: "HOST_SESSION_INVALID", mutate: func(s *SessionFence) {
			s.LastRecordedAt = s.ExpiresAt
		}},
		{name: "missing epoch", reason: "HOST_SESSION_INVALID", mutate: func(s *SessionFence) {
			s.Epoch = 0
		}},
		{name: "missing receipt timestamp", reason: "HOST_SESSION_INVALID", mutate: func(s *SessionFence) {
			s.LastRecordedAt = time.Time{}
		}},
		{name: "receipt without sequence", reason: "HOST_SESSION_INVALID", mutate: func(s *SessionFence) {
			s.LastSequence = 0
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fence
			tc.mutate(&s)
			got := AssessReceiptFreshness(s.Epoch, s.LastSequence, s.IssuedAt, s.ExpiresAt, s.LastRecordedAt, now, time.Minute)
			if got.State != HeartbeatUnknown || got.ReasonCode != tc.reason || !got.ExpiresAt.IsZero() {
				t.Fatalf("unexpected sanitized projection: %+v", got)
			}
		})
	}
}

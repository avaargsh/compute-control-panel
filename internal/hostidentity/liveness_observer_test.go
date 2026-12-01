package hostidentity

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestObserveHostLiveness(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	scope := ObservationScope{TenantID: "tenant-a", HostID: "host-a", ProviderID: "provider-a", ClusterScope: "cluster-a", NodeUID: "uid-a"}
	before := HeartbeatObservation{
		Scope: scope, Epoch: 2, Sequence: 7, ObservedAt: now, LastRecordedAt: now.Add(-time.Second),
		Freshness: HeartbeatFreshness{State: HeartbeatFresh, ExpiresAt: now.Add(10 * time.Second)},
	}
	after := before
	after.ObservedAt = now.Add(2 * time.Second)
	lease := NodeLeaseEvidence{
		Scope: scope, ObservedAt: now.Add(time.Second), ExpiresAt: now.Add(5 * time.Second),
		NodeResourceVersion: "100", LeaseUID: "lease-a", LeaseResourceVersion: "101", Fresh: true,
	}
	for _, tc := range []struct {
		name   string
		mutate func(*HeartbeatObservation, *HeartbeatObservation, *NodeLeaseEvidence, *error, *error)
		order  string
		want   bool
		err    bool
	}{
		{name: "consistent window", order: "HLH", want: true},
		{name: "revoked during read", order: "HLH", err: true, mutate: func(_ *HeartbeatObservation, _ *HeartbeatObservation, _ *NodeLeaseEvidence, e *error, _ *error) {
			*e = errors.New("revoked")
		}},
		{name: "successor epoch", order: "HLH", mutate: func(_ *HeartbeatObservation, h *HeartbeatObservation, _ *NodeLeaseEvidence, _ *error, _ *error) {
			h.Epoch++
		}},
		{name: "same timestamp different sequence", order: "HLH", mutate: func(_ *HeartbeatObservation, h *HeartbeatObservation, _ *NodeLeaseEvidence, _ *error, _ *error) {
			h.Sequence++
		}},
		{name: "missing receipt sequence", order: "H", mutate: func(h *HeartbeatObservation, _ *HeartbeatObservation, _ *NodeLeaseEvidence, _ *error, _ *error) {
			h.Sequence = 0
		}},
		{name: "receipt changes", order: "HLH", mutate: func(_ *HeartbeatObservation, h *HeartbeatObservation, _ *NodeLeaseEvidence, _ *error, _ *error) {
			h.LastRecordedAt = h.ObservedAt
		}},
		{name: "unknown initial heartbeat", order: "H", mutate: func(h *HeartbeatObservation, _ *HeartbeatObservation, _ *NodeLeaseEvidence, _ *error, _ *error) {
			h.Freshness.State = HeartbeatUnknown
		}},
		{name: "lease read fails", order: "HL", err: true, mutate: func(_ *HeartbeatObservation, _ *HeartbeatObservation, _ *NodeLeaseEvidence, _ *error, e *error) {
			*e = errors.New("forbidden")
		}},
		{name: "lease outside bracket", order: "HLH", mutate: func(_ *HeartbeatObservation, _ *HeartbeatObservation, l *NodeLeaseEvidence, _ *error, _ *error) {
			l.ObservedAt = now.Add(-time.Second)
		}},
		{name: "clock rollback", order: "HLH", mutate: func(_ *HeartbeatObservation, h *HeartbeatObservation, _ *NodeLeaseEvidence, _ *error, _ *error) {
			h.ObservedAt = now.Add(-time.Nanosecond)
		}},
		{name: "expired during collection", order: "HLH", mutate: func(_ *HeartbeatObservation, h *HeartbeatObservation, l *NodeLeaseEvidence, _ *error, _ *error) {
			h.ObservedAt = l.ExpiresAt
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, a, l := before, after, lease
			var rereadErr, leaseErr error
			if tc.mutate != nil {
				tc.mutate(&b, &a, &l, &rereadErr, &leaseErr)
			}
			var order strings.Builder
			read := func(ctx context.Context) (HeartbeatObservation, error) {
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("read without deadline")
				}
				order.WriteByte('H')
				if order.Len() == 1 {
					return b, nil
				}
				return a, rereadErr
			}
			readLease := func(ctx context.Context) (NodeLeaseEvidence, error) {
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("lease read without deadline")
				}
				order.WriteByte('L')
				return l, leaseErr
			}
			got, err := ObserveHostLiveness(context.Background(), scope, read, readLease, 10*time.Second)
			if (err != nil) != tc.err || order.String() != tc.order || got.Corroborated != tc.want {
				t.Fatalf("result=%+v err=%v order=%s; want corroborated=%t order=%s", got, err, order.String(), tc.want, tc.order)
			}
			if tc.want && !got.ExpiresAt.Equal(l.ExpiresAt) {
				t.Fatalf("unexpected expiry: %+v", got)
			}
			if !tc.want && !got.ExpiresAt.IsZero() {
				t.Fatalf("failed observation retained expiry: %+v", got)
			}
		})
	}
}

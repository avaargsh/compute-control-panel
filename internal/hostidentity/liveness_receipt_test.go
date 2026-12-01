package hostidentity

import (
	"context"
	"testing"
	"time"
)

func TestHostLivenessReceiptRecheck(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	scope := ObservationScope{TenantID: "tenant-a", HostID: "host-a", ProviderID: "provider-a", ClusterScope: "cluster-a", NodeUID: "uid-a"}
	observe := func(at time.Time, epoch, seq int64, nodeRV, leaseUID, leaseRV string) HostLivenessReceipt {
		t.Helper()
		h := HeartbeatObservation{Scope: scope, Epoch: epoch, Sequence: seq, ObservedAt: at, LastRecordedAt: now.Add(-time.Second), Freshness: HeartbeatFreshness{State: HeartbeatFresh, ExpiresAt: now.Add(20 * time.Second)}}
		l := NodeLeaseEvidence{Scope: scope, ObservedAt: at.Add(time.Second), ExpiresAt: now.Add(12 * time.Second), NodeResourceVersion: nodeRV, LeaseUID: leaseUID, LeaseResourceVersion: leaseRV, Fresh: true}
		reads := 0
		result, err := ObserveHostLiveness(context.Background(), scope, func(context.Context) (HeartbeatObservation, error) {
			reads++
			if reads == 2 {
				h.ObservedAt = at.Add(2 * time.Second)
			}
			return h, nil
		}, func(context.Context) (NodeLeaseEvidence, error) { return l, nil }, 10*time.Second)
		if err != nil || !result.Corroborated {
			t.Fatalf("observation: %+v %v", result, err)
		}
		receipt, ok := result.Receipt()
		if !ok {
			t.Fatal("missing bracketed receipt")
		}
		return receipt
	}
	first := observe(now, 2, 7, "100", "lease-a", "101")
	next := observe(now.Add(time.Second), 2, 7, "100", "lease-a", "101")
	at := now.Add(3 * time.Second)
	got, ok := RecheckHostLivenessReceipt(scope, first, next, at)
	if !ok {
		t.Fatal("stable source rejected")
	}
	observed, expires, ok := got.Window(scope, at)
	if !ok || !observed.Equal(now.Add(2*time.Second)) || !expires.Equal(now.Add(10*time.Second)) {
		t.Fatalf("window: %v %v %v", observed, expires, ok)
	}
	for _, tc := range []struct {
		name            string
		epoch, seq      int64
		node, lease, rv string
	}{
		{"epoch", 3, 7, "100", "lease-a", "101"}, {"sequence", 2, 8, "100", "lease-a", "101"}, {"node version", 2, 7, "102", "lease-a", "101"}, {"lease UID", 2, 7, "100", "lease-b", "101"}, {"lease version", 2, 7, "100", "lease-a", "102"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := RecheckHostLivenessReceipt(scope, first, observe(now.Add(time.Second), tc.epoch, tc.seq, tc.node, tc.lease, tc.rv), at); ok {
				t.Fatal("changed source accepted")
			}
		})
	}
	foreign := scope
	foreign.TenantID = "foreign"
	if _, ok := RecheckHostLivenessReceipt(foreign, first, next, at); ok {
		t.Fatal("foreign scope accepted")
	}
	if _, ok := RecheckHostLivenessReceipt(scope, next, first, at); ok {
		t.Fatal("rollback accepted")
	}
	if _, ok := RecheckHostLivenessReceipt(scope, first, next, now.Add(2*time.Second)); ok {
		t.Fatal("future current accepted")
	}
	if _, ok := RecheckHostLivenessReceipt(scope, first, next, now.Add(10*time.Second)); ok {
		t.Fatal("expired initial window accepted")
	}
	if _, ok := RecheckHostLivenessReceipt(scope, first, HostLivenessReceipt{}, at); ok {
		t.Fatal("missing current receipt accepted")
	}
	if _, ok := (HostLiveness{Corroborated: true, ExpiresAt: now.Add(time.Minute)}).Receipt(); ok {
		t.Fatal("bare liveness accepted")
	}
}

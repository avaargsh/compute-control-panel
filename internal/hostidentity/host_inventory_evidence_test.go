package hostidentity

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestHostInventoryEvidenceProjection(t *testing.T) {
	start := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	scope := ObservationScope{TenantID: "tenant-a", HostID: "host-a", ProviderID: "provider-a", ClusterScope: "cluster-a", NodeUID: "node-a"}
	h := HeartbeatObservation{Scope: scope, Epoch: 2, Sequence: 7, ObservedAt: start, LastRecordedAt: start.Add(-time.Second), Freshness: HeartbeatFreshness{State: HeartbeatFresh, ExpiresAt: start.Add(20 * time.Second)}}
	l := NodeLeaseEvidence{Scope: scope, ObservedAt: start.Add(time.Second), ExpiresAt: start.Add(12 * time.Second), NodeResourceVersion: "node-rv", LeaseUID: "lease-a", LeaseResourceVersion: "lease-rv", Fresh: true}
	reads := 0
	live, err := ObserveHostLiveness(context.Background(), scope, func(context.Context) (HeartbeatObservation, error) {
		reads++
		if reads == 2 {
			h.ObservedAt = start.Add(2 * time.Second)
		}
		return h, nil
	}, func(context.Context) (NodeLeaseEvidence, error) { return l, nil }, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	r, ok := live.Receipt()
	if !ok {
		t.Fatal("missing bracketed receipt")
	}
	at := start.Add(2 * time.Second)
	want := HostInventoryEvidence{HostID: scope.HostID, ProviderID: scope.ProviderID, ClusterScope: scope.ClusterScope, NodeUID: scope.NodeUID, NodeResourceVersion: l.NodeResourceVersion, LeaseUID: l.LeaseUID, LeaseResourceVersion: l.LeaseResourceVersion, LastRecordedAt: h.LastRecordedAt, ObservedAt: at, ExpiresAt: start.Add(10 * time.Second)}
	got, ok := r.InventoryEvidence(scope, at)
	if !ok || got != want {
		t.Fatalf("projection = %+v, %v; want %+v", got, ok, want)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for key := range fields {
		keys[key] = true
	}
	allowed := map[string]bool{"host_id": true, "provider_id": true, "cluster_scope": true, "node_uid": true, "node_resource_version": true, "lease_uid": true, "lease_resource_version": true, "last_recorded_at": true, "observed_at": true, "expires_at": true}
	if !reflect.DeepEqual(keys, allowed) {
		t.Fatalf("unexpected serialized fields: %v", keys)
	}
	if got, ok := r.InventoryEvidence(scope, want.ExpiresAt.Add(-time.Nanosecond)); !ok || got != want {
		t.Fatalf("last valid instant rejected: %+v %v", got, ok)
	}
	cases := []struct {
		name     string
		receipt  HostLivenessReceipt
		expected ObservationScope
		now      time.Time
	}{
		{"zero receipt", HostLivenessReceipt{}, scope, at},
		{"zero clock", r, scope, time.Time{}},
		{"future", r, scope, at.Add(-time.Nanosecond)},
		{"expiry", r, scope, want.ExpiresAt},
		{"after expiry", r, scope, want.ExpiresAt.Add(time.Second)},
	}
	for _, field := range []string{"tenant", "host", "provider", "cluster", "node"} {
		foreign := scope
		switch field {
		case "tenant":
			foreign.TenantID = "foreign"
		case "host":
			foreign.HostID = "foreign"
		case "provider":
			foreign.ProviderID = "foreign"
		case "cluster":
			foreign.ClusterScope = "foreign"
		case "node":
			foreign.NodeUID = "foreign"
		}
		cases = append(cases, struct {
			name     string
			receipt  HostLivenessReceipt
			expected ObservationScope
			now      time.Time
		}{"foreign " + field, r, foreign, at})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if view, ok := tc.receipt.InventoryEvidence(tc.expected, tc.now); ok || view != (HostInventoryEvidence{}) {
				t.Fatalf("invalid receipt leaked view: %+v %v", view, ok)
			}
		})
	}
}

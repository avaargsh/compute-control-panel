package httpapi

import (
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

func TestDRAHistoryContentDigests(t *testing.T) {
	scope := DRAHistoryScope{"tenant-a", "provider-a", "cluster-a", "tenant-a"}
	pin := provider.KueuePreDeleteDRASnapshot{
		TenantID: "tenant-a", ProviderID: "provider-a", Namespace: "tenant-a",
		ObservedAt: time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC),
		Devices:    []provider.DRAAllocatedDevice{{Request: "gpu", Driver: "gpu.example.com", Pool: "pool", Device: "gpu-a"}},
	}
	var queue provider.KueueQueueBindingEvidence
	queue.LocalQueue.UID = "lq-a"
	var ops postgres.HistoricalReleaseOperations
	ops.Create.ID = "create-a"
	ops.Delete.ID = "delete-a"
	ops.Delete.Version = 4
	ops.Absence.ObservationID = "observation-a"
	ops.Absence.EventID = "event-a"
	ops.Absence.Observation.ObservedAt = pin.ObservedAt.Add(time.Minute)
	base, err := draHistoryContentDigests(scope, pin, queue, ops)
	if err != nil || base[0] == base[1] || len(base[0]) != 71 || len(base[1]) != 71 {
		t.Fatalf("invalid history digests: %v %v", base, err)
	}
	for _, tc := range []struct {
		name string
		side int
	}{
		{"device", 0}, {"queue", 0}, {"delete version", 1}, {"observation", 1},
		{"event", 1}, {"route", 2}, {"timezone", -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, p, q, o := scope, pin, queue, ops
			p.Devices = append([]provider.DRAAllocatedDevice(nil), pin.Devices...)
			switch tc.name {
			case "device":
				p.Devices[0].Device = "gpu-b"
			case "queue":
				q.LocalQueue.UID = "successor"
			case "delete version":
				o.Delete.Version++
			case "observation":
				o.Absence.Observation.ResourceVersion = "new"
			case "event":
				o.Absence.EventID = "other"
			case "route":
				s.ClusterID = "other"
			case "timezone":
				zone := time.FixedZone("offset", 3600)
				p.ObservedAt = p.ObservedAt.In(zone)
				o.Absence.Observation.ObservedAt = o.Absence.Observation.ObservedAt.In(zone)
			}
			got, err := draHistoryContentDigests(s, p, q, o)
			if err != nil {
				t.Fatal(err)
			}
			for i := range base {
				wantChange := tc.side == i || tc.side == 2
				if (got[i] != base[i]) != wantChange {
					t.Fatalf("digest %d changed=%t, expected=%t", i, got[i] != base[i], wantChange)
				}
			}
		})
	}
}

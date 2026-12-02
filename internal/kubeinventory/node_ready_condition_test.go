package kubeinventory

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/observation"
)

func TestNodeInventoryRejectsAmbiguousReadyConditions(t *testing.T) {
	for _, tc := range []struct {
		name       string
		conditions string
		want       observation.Condition
		reason     string
	}{
		{"missing status before True", `[{"type":"Ready"},{"type":"Ready","status":"True"}]`, observation.ConditionUnknown, "READY_CONDITION_CONFLICT"},
		{"empty status before True", `[{"type":"Ready","status":""},{"type":"Ready","status":"True"}]`, observation.ConditionUnknown, "READY_CONDITION_CONFLICT"},
		{"duplicate True", `[{"type":"Ready","status":"True"},{"type":"Ready","status":"True"}]`, observation.ConditionUnknown, "READY_CONDITION_CONFLICT"},
		{"conflicting Ready", `[{"type":"Ready","status":"False"},{"type":"Ready","status":"True"}]`, observation.ConditionUnknown, "READY_CONDITION_CONFLICT"},
		{"single Ready", `[{"type":"Ready","status":"True"}]`, observation.ConditionAvailable, ""},
		{"unrelated condition", `[{"type":"DiskPressure","status":"False"},{"type":"Ready","status":"True"}]`, observation.ConditionAvailable, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader, _ := fixtureReader(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"metadata":{"resourceVersion":"1"},"items":[{"metadata":{"name":"worker-a","uid":"u1","resourceVersion":"1"},"status":{"conditions":%s}}]}`, tc.conditions)
			})
			snapshot, err := reader.ListObservations(context.Background(), "tenant-a", []string{"project-a"})
			if err != nil || len(snapshot.Items) != 1 {
				t.Fatalf("unexpected inventory: %+v err=%v", snapshot, err)
			}
			got := snapshot.Items[0]
			if got.Condition != tc.want || got.ReasonCode != tc.reason {
				t.Fatalf("ambiguous Ready state: got %s/%s want %s/%s", got.Condition, got.ReasonCode, tc.want, tc.reason)
			}
		})
	}
}

func TestCordonedNodePreservesHealthDiagnosis(t *testing.T) {
	for _, tc := range []struct {
		name       string
		conditions string
		deletion   string
		want       observation.Status
		reason     string
	}{
		{"Ready", `[{"type":"Ready","status":"True"}]`, "", observation.StatusDegraded, "NODE_UNSCHEDULABLE"},
		{"NotReady", `[{"type":"Ready","status":"False"}]`, "", observation.StatusUnavailable, "NODE_NOT_READY"},
		{"Unknown", `[{"type":"Ready","status":"Unknown"}]`, "", observation.StatusUnknown, "NODE_READY_UNKNOWN"},
		{"missing", `[]`, "", observation.StatusUnknown, "NODE_READY_MISSING"},
		{"invalid", `[{"type":"Ready","status":"Invalid"}]`, "", observation.StatusUnknown, "NODE_READY_MISSING"},
		{"conflict", `[{"type":"Ready","status":"True"},{"type":"Ready","status":"False"}]`, "", observation.StatusUnknown, "READY_CONDITION_CONFLICT"},
		{"terminating", `[{"type":"Ready","status":"True"}]`, `,"deletionTimestamp":"2026-11-21T07:59:00Z"`, observation.StatusUnavailable, "NODE_TERMINATING"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader, _ := fixtureReader(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"metadata":{"resourceVersion":"3"},"items":[{"metadata":{"name":"worker-a","uid":"u1","resourceVersion":"3"%s},"spec":{"unschedulable":true},"status":{"conditions":%s,"capacity":{"nvidia.com/gpu":"4"},"allocatable":{"nvidia.com/gpu":"3"}}}]}`, tc.deletion, tc.conditions)
			})
			snapshot, err := reader.ListObservations(context.Background(), "tenant-a", []string{"project-a"})
			if err != nil || len(snapshot.Items) != 2 {
				t.Fatalf("expected Node and GPU report: items=%d err=%v", len(snapshot.Items), err)
			}
			record := snapshot.Items[0]
			view, err := observation.Project(record, record.ObservedAt)
			if err != nil || view.Status != tc.want || view.ReasonCode != tc.reason || view.Resource.UID != "u1" {
				t.Fatalf("unexpected cordoned Node health: %+v err=%v, want %s/%s", view, err, tc.want, tc.reason)
			}
			gpu := snapshot.Items[1]
			device, err := observation.Project(gpu, gpu.ObservedAt)
			if err != nil || device.Status != observation.StatusUnknown ||
				device.ReasonCode != "NODE_ALLOCATABLE_NOT_FREE_CAPACITY" || device.Quantity == nil ||
				device.Quantity.Capacity != "4" || device.Quantity.Allocatable != "3" ||
				device.Resource.NodeUID != "u1" || device.Resource.UID != "" {
				t.Fatalf("node status must not change raw GPU quantity or imply device availability: %+v err=%v", device, err)
			}
		})
	}
}

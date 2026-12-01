package gpuobservation

import (
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/observation"
)

func TestSummarizeNodeReferences(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 5, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		mutate func(*observation.View, **CorrelatedObservation)
		want   ReferenceState
	}{
		{"positive references", nil, ReferencesMatched},
		{"synthetic source", func(n *observation.View, _ **CorrelatedObservation) { n.Source = "synthetic/demo" }, ReferencesUnknown},
		{"missing", func(_ *observation.View, c **CorrelatedObservation) { *c = nil }, ReferencesUnknown},
		{"new node UID", func(n *observation.View, _ **CorrelatedObservation) { n.Resource.NodeUID = "replacement" }, ReferencesConflict},
		{"different cluster", func(n *observation.View, _ **CorrelatedObservation) { n.Resource.ClusterID = "other" }, ReferencesConflict},
		{"missing collector revision", func(_ *observation.View, c **CorrelatedObservation) { (*c).NodeResourceVersion = "" }, ReferencesUnknown},
		{"different revision", func(_ *observation.View, c **CorrelatedObservation) { (*c).NodeResourceVersion = "different" }, ReferencesConflict},
		{"node expired exactly", func(n *observation.View, _ **CorrelatedObservation) { n.ExpiresAt = now }, ReferencesStale},
		{"collection at TTL", func(_ *observation.View, c **CorrelatedObservation) {
			(*c).Snapshot.StartedAt = now.Add(-2 * time.Second)
		}, ReferencesStale},
		{"clock in future", func(_ *observation.View, c **CorrelatedObservation) { (*c).Snapshot.FinishedAt = now.Add(time.Second) }, ReferencesUnknown},
		{"other scope", func(_ *observation.View, c **CorrelatedObservation) { (*c).Namespace = "other" }, ReferencesConflict},
		{"foreign claim", func(_ *observation.View, c **CorrelatedObservation) {
			(*c).Snapshot.ClaimReferences[0].ClaimNamespace = "other"
		}, ReferencesConflict},
		{"foreign assignment", func(_ *observation.View, c **CorrelatedObservation) {
			(*c).Snapshot.PluginAssignments[0].Namespace = "other"
		}, ReferencesConflict},
		{"no matching references", func(_ *observation.View, c **CorrelatedObservation) {
			(*c).Snapshot.PluginAssignments = (*c).Snapshot.PluginAssignments[2:]
			(*c).Snapshot.ClaimReferences = nil
		}, ReferencesUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := observation.View{
				Resource: observation.ResourceRef{Kind: "NodeGPUResource", ClusterID: "cluster-a", NodeUID: "uid", ResourceVersion: "rv"},
				Quantity: &observation.Quantity{ResourceName: "nvidia.com/gpu", Capacity: "4", Allocatable: "3"},
				Source:   "kubernetes/core/v1/node.status",
				Status:   observation.StatusUnknown, ObservedAt: now.Add(-time.Second), ExpiresAt: now.Add(time.Second),
			}
			c := &CorrelatedObservation{Namespace: "ns", NodeUID: "uid", NodeResourceVersion: "rv", Snapshot: PodResourceSnapshot{
				StartedAt: now.Add(-time.Second), FinishedAt: now,
				PluginAssignments: []PluginAssignment{
					{Namespace: "ns", Pod: "one", ResourceName: "nvidia.com/gpu", DeviceID: "shared-id"},
					{Namespace: "ns", Pod: "two", ResourceName: "nvidia.com/gpu", DeviceID: "shared-id"},
					{Namespace: "ns", Pod: "three", ResourceName: "example.com/other"},
				},
				ClaimReferences: []ClaimAssignment{{Namespace: "ns", ClaimNamespace: "ns"}},
			}}
			if tc.mutate != nil {
				tc.mutate(&n, &c)
			}
			got := SummarizeNodeReferences(n, c, "cluster-a", "ns", now, 2*time.Second)
			if got.State != tc.want {
				t.Fatalf("state=%s want %s", got.State, tc.want)
			}
			if tc.want == ReferencesMatched {
				if got.Counts == nil || *got.Counts != (NodeReferenceCounts{2, 1}) {
					t.Fatalf("wrong reference counts: %+v", got.Counts)
				}
			} else if got.Counts != nil {
				t.Fatal("unproven evidence exposed reference counts")
			}
		})
	}
}

package provider

import "testing"

func TestAssembleDRAHistoricalCandidate(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(*ReleaseEvidenceCandidate)
		valid bool
	}{
		{name: "exact durable history", valid: true},
		{name: "wrong queue", edit: func(c *ReleaseEvidenceCandidate) { c.PriorQueue.Job.Pod.UID = "other" }},
		{name: "wrong delete", edit: func(c *ReleaseEvidenceCandidate) { c.Delete.TargetResourceUID = "other" }},
		{name: "missing provider absence", edit: func(c *ReleaseEvidenceCandidate) { c.ProviderAbsence.OperationID = "" }},
		{name: "multi-device history unsupported", edit: func(c *ReleaseEvidenceCandidate) {
			c.PreDeleteSnapshot.Devices = append(c.PreDeleteSnapshot.Devices, c.PreDeleteSnapshot.Devices[0])
			c.PreDeleteSnapshot.Digest = kueuePreDeleteSnapshotDigest(*c.PreDeleteSnapshot)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := releaseCandidateFixture()
			c.PriorQueue.Job.KueuePodSetAssignmentsJSON = "[]"
			if tc.edit != nil {
				tc.edit(&c)
			}
			got, err := AssembleDRAHistoricalCandidate(*c.PreDeleteSnapshot, c.PriorQueue, c.Create, c.Delete, c.ProviderAbsence)
			if tc.valid {
				if err != nil || got.PriorPodClaim != c.PriorPodClaim || got.ExpectedAllocationID != c.Create.AllocationID ||
					got.PreDeleteSnapshot == nil || got.PreDeleteSnapshot.Digest != c.PreDeleteSnapshot.Digest ||
					got.PodAbsent != (KubernetesPodAbsentObservation{}) || got.ClaimAbsent != nil ||
					got.ClaimUnallocated != (DRAClaimUnallocatedObservation{}) || got.QuotaCleared != (KueueQuotaClearedObservation{}) {
					t.Fatalf("historical assembly: %+v err=%v", got, err)
				}
			} else if err == nil || got.Create.ID != "" || got.PreDeleteSnapshot != nil {
				t.Fatalf("invalid history accepted: %+v err=%v", got, err)
			}
		})
	}
}

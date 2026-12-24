package provider

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestResolveDRAHistoricalCandidate(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mutate    func(*KueuePreDeleteDRASnapshot, *ReleaseEvidenceCandidate, *DRAUnprepareEvent)
		missing   bool
		lookupErr error
		loadErr   error
		wantLoads int
		wantErr   error
	}{
		{name: "exact history", wantLoads: 1},
		{name: "missing snapshot", missing: true, wantErr: ErrUncorrelatedDRAUnprepare},
		{name: "ambiguous history", lookupErr: ErrOperationConflict, wantErr: ErrOperationConflict},
		{name: "foreign snapshot", mutate: func(s *KueuePreDeleteDRASnapshot, _ *ReleaseEvidenceCandidate, _ *DRAUnprepareEvent) {
			s.TenantID = "foreign"
			s.Digest = kueuePreDeleteSnapshotDigest(*s)
		}, wantErr: ErrUncorrelatedDRAUnprepare},
		{name: "receipt before allocation observation", mutate: func(s *KueuePreDeleteDRASnapshot, _ *ReleaseEvidenceCandidate, e *DRAUnprepareEvent) {
			e.CompletedAt = s.ObservedAt.Add(-time.Second)
		}, wantErr: ErrUncorrelatedDRAUnprepare},
		{name: "foreign operation", mutate: func(_ *KueuePreDeleteDRASnapshot, c *ReleaseEvidenceCandidate, _ *DRAUnprepareEvent) {
			c.Delete.TenantID = "foreign"
		}, wantLoads: 1, wantErr: ErrUncorrelatedDRAUnprepare},
		{name: "missing independent Pod absence", mutate: func(_ *KueuePreDeleteDRASnapshot, c *ReleaseEvidenceCandidate, _ *DRAUnprepareEvent) {
			c.PodAbsent = KubernetesPodAbsentObservation{}
		}, wantLoads: 1, wantErr: ErrUncorrelatedDRAUnprepare},
		{name: "loader unavailable", loadErr: context.DeadlineExceeded, wantLoads: 1, wantErr: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := releaseCandidateFixture()
			snapshot := cloneKueuePreDeleteDRASnapshot(*candidate.PreDeleteSnapshot)
			_, private := unprepareTestAuthority()
			event := unprepareTestReceipt(private).Event
			candidate.PreDeleteSnapshot = nil
			if tc.mutate != nil {
				tc.mutate(&snapshot, &candidate, &event)
			}
			loads := 0
			lookup := func(_ context.Context, tenant, provider string, got DRAUnprepareEvent) (KueuePreDeleteDRASnapshot, bool, error) {
				if tenant != "tenant-a" || provider != "provider-a" || got != event {
					t.Fatal("lookup lost authenticated scope")
				}
				return snapshot, !tc.missing, tc.lookupErr
			}
			load := func(_ context.Context, pin KueuePreDeleteDRASnapshot) (ReleaseEvidenceCandidate, error) {
				loads++
				if pin.Digest != snapshot.Digest {
					t.Fatal("loader lost immutable lookup identity")
				}
				return candidate, tc.loadErr
			}
			got, err := ResolveDRAHistoricalCandidate(context.Background(), "tenant-a", "provider-a", event, lookup, load)
			if !errors.Is(err, tc.wantErr) || loads != tc.wantLoads {
				t.Fatalf("err=%v want=%v loads=%d want=%d", err, tc.wantErr, loads, tc.wantLoads)
			}
			if tc.wantErr != nil {
				if got.PreDeleteSnapshot != nil || got.ExpectedAllocationID != "" {
					t.Fatal("partial candidate escaped rejection")
				}
				return
			}
			if got.PreDeleteSnapshot == nil || got.PreDeleteSnapshot.Digest != snapshot.Digest || got.ExpectedAllocationID != "allocation-a" {
				t.Fatalf("exact candidate not resolved: %+v", got)
			}
		})
	}
}

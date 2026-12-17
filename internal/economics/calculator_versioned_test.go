package economics

import (
	"errors"
	"testing"
	"time"
)

func TestVersionedCostV1Compatibility(t *testing.T) {
	u, rates := goldenInputs(t)
	u.AllocationGeneration = 1
	legacy, err := Calculate(u, rates)
	if err != nil {
		t.Fatal(err)
	}
	versioned, err := CalculateVersioned(u, rates, CalculationVersion)
	if err != nil {
		t.Fatal(err)
	}
	got, err := CalculateVersioned(u, rates, DocumentedCalculationVersion)
	if err != nil {
		t.Fatal(err)
	}
	if got.TotalDirectWorkloadCost != "66.00" || got.TotalAllocatedGPUHours != "6.0" || len(got.Segments) != 2 {
		t.Fatalf("unexpected result: %+v", got)
	}
	old := []string{"sha256:c993ea8cc657656826fca371524a93449393b40511a91844770436709305fb18", "sha256:1d2f6244318a73dd0fbb1f5d1a772f99a6a08c31fa992a749e70c4c5548ee29b"}
	want := []string{"sha256:da3127529e53452faa4f62a7db17e7f9e5f5602c9beb342d3cc4479e30363b88", "sha256:d33c805db6165cd0a8e78fff390486b44b5e1d3b7d0157889a0e0b722eb70cb0"}
	for i, s := range got.Segments {
		if s.CalculationInputDigest != want[i] || legacy.Segments[i].CalculationInputDigest != old[i] || versioned.Segments[i] != legacy.Segments[i] || s.Amount != legacy.Segments[i].Amount || s.PricedQuantity != legacy.Segments[i].PricedQuantity {
			t.Fatalf("segment %d: canonical=%+v legacy=%+v", i, s, legacy.Segments[i])
		}
	}
	u.Start = u.Start.In(time.FixedZone("east", 8*3600))
	u.End = u.End.In(time.FixedZone("west", -5*3600))
	u.SourceEventIDs[0], u.SourceEventIDs[1] = u.SourceEventIDs[1], u.SourceEventIDs[0]
	rates[0].RateAmount = "10.000"
	rates[1].RateAmount = "12"
	replay, err := CalculateVersioned(u, rates, DocumentedCalculationVersion)
	if err != nil {
		t.Fatal(err)
	}
	if len(replay.Segments) != len(got.Segments) {
		t.Fatalf("replay segment count changed: %d", len(replay.Segments))
	}
	for i, s := range replay.Segments {
		if s != got.Segments[i] {
			t.Errorf("equivalent input changed segment %d: first=%+v replay=%+v", i, got.Segments[i], s)
		}
	}
	for i, canonical := range []string{"10", "12"} {
		if got.Segments[i].RateAmount != canonical || legacy.Segments[i].RateAmount != canonical+".00" {
			t.Errorf("segment %d rate: canonical=%q legacy=%q", i, got.Segments[i].RateAmount, legacy.Segments[i].RateAmount)
		}
	}
	if rates[0].RateAmount != "10.000" || rates[1].RateAmount != "12" {
		t.Fatal("calculation mutated source rate cards")
	}
}

func TestVersionedCostV1RejectsUnsupportedEvidence(t *testing.T) {
	u, rates := goldenInputs(t)
	if _, err := CalculateVersioned(u, rates, "unknown"); !errors.Is(err, ErrUnsupportedCalculationVersion) {
		t.Fatalf("unsupported version: %v", err)
	}
	for _, edit := range []func(*UsageInterval){func(u *UsageInterval) { u.AttributionMethod = "DEVICE_BINDING" }, func(u *UsageInterval) { u.EvidenceSetID = "existing-evidence" }} {
		v := u
		edit(&v)
		if got, err := CalculateVersioned(v, rates, DocumentedCalculationVersion); !errors.Is(err, ErrInvalidUsage) || len(got.Segments) != 0 {
			t.Fatalf("unrepresentable evidence: %+v %v", got, err)
		}
	}
}

func TestVersionedCostV1CanonicalNullsAndText(t *testing.T) {
	u, rates := goldenInputs(t)
	u.TenantID = "客户<&>\u2028\u2029\\u2028"
	u.Start = u.Start.Add(time.Nanosecond)
	rates[0].PoolID = ""
	rates[1].PoolID = ""
	got, err := CalculateVersioned(u, rates, DocumentedCalculationVersion)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"sha256:96a5d9b5380215d2043a1733d2bd20885c29c7a2cfddf368f33d8c2687fddf55",
		"sha256:28fc2b12b0ad7db72f9c1a67261889bcdeaaf436ff67c02f7ab3249df1a05ead",
	}
	if len(got.Segments) != len(want) {
		t.Fatalf("segments=%d", len(got.Segments))
	}
	for i, segment := range got.Segments {
		if segment.CalculationInputDigest != want[i] {
			t.Fatalf("segment %d: got %s, want %s", i, segment.CalculationInputDigest, want[i])
		}
	}
}

func TestVersionedCostV1PreservesIncompleteAndRateGap(t *testing.T) {
	u, rates := goldenInputs(t)
	u.SourceCoverage = 0.5
	got, err := CalculateVersioned(u, rates, DocumentedCalculationVersion)
	if err != nil || got.Status != StatusIncomplete || got.Reason != ReasonIncompleteSource || len(got.Segments) != 0 {
		t.Fatalf("incomplete=%+v err=%v", got, err)
	}
	u.SourceCoverage = 1
	got, err = CalculateVersioned(u, rates[:1], DocumentedCalculationVersion)
	if err != nil || got.Status != StatusIncomplete || got.Reason != ReasonRateGap || len(got.Segments) != 0 {
		t.Fatalf("rate gap=%+v err=%v", got, err)
	}
}

func TestVersionedCostV1RejectsConflictingRateVersion(t *testing.T) {
	for _, sameAmount := range []bool{false, true} {
		name := "changed_price"
		if sameAmount {
			name = "changed_window_only"
		}
		t.Run(name, func(t *testing.T) {
			u, rates := goldenInputs(t)
			rates[1].RateCardID = rates[0].RateCardID
			rates[1].Version = rates[0].Version
			if sameAmount {
				rates[1].RateAmount = rates[0].RateAmount
				rates[1].SourceRef = rates[0].SourceRef
			}
			got, err := CalculateVersioned(u, rates, DocumentedCalculationVersion)
			if !errors.Is(err, ErrInvalidRate) || len(got.Segments) != 0 || got.TotalDirectWorkloadCost != "" {
				t.Fatalf("conflicting immutable rate version: result=%+v err=%v", got, err)
			}
			legacy, err := CalculateVersioned(u, rates, CalculationVersion)
			if err != nil || len(legacy.Segments) != 2 {
				t.Fatalf("legacy calculation changed: result=%+v err=%v", legacy, err)
			}
		})
	}
}

func TestVersionedCostV1AcceptsDistinctRateVersions(t *testing.T) {
	u, rates := goldenInputs(t)
	rates[1].RateCardID = rates[0].RateCardID
	got, err := CalculateVersioned(u, rates, DocumentedCalculationVersion)
	if err != nil || len(got.Segments) != 2 || got.TotalDirectWorkloadCost != "66.00" {
		t.Fatalf("distinct immutable versions: result=%+v err=%v", got, err)
	}
}

func TestVersionedCostV1RateIdentityScopeAndOverlap(t *testing.T) {
	t.Run("unrelated_provider", func(t *testing.T) {
		u, rates := goldenInputs(t)
		unrelated := rates[0]
		unrelated.ProviderID = "other-provider"
		rates = append(rates, unrelated)
		got, err := CalculateVersioned(u, rates, DocumentedCalculationVersion)
		if err != nil || got.TotalDirectWorkloadCost != "66.00" {
			t.Fatalf("unrelated rate changed pricing: %+v %v", got, err)
		}
	})
	t.Run("overlap", func(t *testing.T) {
		u, rates := goldenInputs(t)
		rates[0].EffectiveTo = nil
		got, err := CalculateVersioned(u, rates, DocumentedCalculationVersion)
		if !errors.Is(err, ErrAmbiguousRate) || len(got.Segments) != 0 {
			t.Fatalf("overlap behavior changed: %+v %v", got, err)
		}
	})
}

package facility

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// This fixture pins the v1 canonical serialization independently of the
// current implementation. A future digest format needs an explicit version,
// not a silent change to existing approval references.
func TestCanonicalMappingV1HistoricalDigest(t *testing.T) {
	pin := MappingPin{FacilityID: "site-a", TopologyRevision: "rev-1", TopologyDigest: "sha256:" + strings.Repeat("a", 64)}
	entries := []MappingEntry{
		{Scope: ConstraintScope{Kind: Power, Scope: ScopeFacility}, Domain: Domain{ID: "site-a-power", Kind: Power}},
		{Scope: ConstraintScope{Kind: Cooling, Scope: ScopeFacility}, Domain: Domain{ID: "site-a-cooling", Kind: Cooling}},
		{Scope: ConstraintScope{Kind: Power, Scope: ScopeRack, ID: "rack-1"}, Domain: Domain{ID: "rack-1-power", Kind: Power}},
		{Scope: ConstraintScope{Kind: Power, Scope: ScopePowerDomain, ID: "feed-1"}, Domain: Domain{ID: "feed-1-power", Kind: Power}},
		{Scope: ConstraintScope{Kind: Cooling, Scope: ScopeCoolingDomain, ID: "loop-1"}, Domain: Domain{ID: "loop-1-cooling", Kind: Cooling}},
		{Scope: ConstraintScope{Kind: Cooling, Scope: ScopeCDU, ID: "cdu-1", SourceID: "source-a"}, Domain: Domain{ID: "cdu-a-cooling", Kind: Cooling}},
		{Scope: ConstraintScope{Kind: Cooling, Scope: ScopeCDU, ID: "cdu-1", SourceID: "source-b"}, Domain: Domain{ID: "cdu-b-cooling", Kind: Cooling}},
	}
	const historicalDigest = "sha256:bbef3a1361ab53aaf9ed81b60131773f851353861509f6ea36c9537373ad5ede"
	want := []Domain{
		{ID: "cdu-a-cooling", Kind: Cooling}, {ID: "cdu-b-cooling", Kind: Cooling},
		{ID: "feed-1-power", Kind: Power}, {ID: "loop-1-cooling", Kind: Cooling},
		{ID: "rack-1-power", Kind: Power}, {ID: "site-a-cooling", Kind: Cooling}, {ID: "site-a-power", Kind: Power},
	}
	for _, reverse := range []bool{false, true} {
		rows := slices.Clone(entries)
		if reverse {
			slices.Reverse(rows)
		}
		m, err := NewCanonicalMapping(pin, rows)
		if err != nil {
			t.Fatal(err)
		}
		if got := m.Digest(); got != historicalDigest {
			t.Fatalf("v1 digest changed: %s; want %s", got, historicalDigest)
		}
		scopes := make([]ConstraintScope, 0, len(rows))
		for _, row := range rows {
			scopes = append(scopes, row.Scope)
		}
		got, err := m.ResolveApproved(pin, historicalDigest, scopes)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("v1 fixture resolution: %v, %v; want %v", got, err, want)
		}
	}
}

// Exercise the existing documented bounded roster behavior at both limits.
// The fixture proves identity translation only, not physical topology coverage.
func TestCanonicalMappingV1RosterBounds(t *testing.T) {
	pin := MappingPin{FacilityID: "site-a", TopologyRevision: "rev-1", TopologyDigest: "sha256:" + strings.Repeat("a", 64)}
	rows := []MappingEntry{{Scope: ConstraintScope{Kind: Cooling, Scope: ScopeFacility}, Domain: Domain{ID: "cooling", Kind: Cooling}}}
	for i := 0; i < 4096; i++ {
		id := fmt.Sprintf("rack-%04d", i)
		rows = append(rows, MappingEntry{Scope: ConstraintScope{Kind: Power, Scope: ScopeRack, ID: id}, Domain: Domain{ID: id, Kind: Power}})
	}
	m, err := NewCanonicalMapping(pin, rows[:4096])
	if err != nil {
		t.Fatalf("4096 entries: %v", err)
	}
	if got, err := NewCanonicalMapping(pin, rows); got != nil || !errors.Is(err, ErrInvalidCanonicalMapping) {
		t.Fatalf("4097 entries: %v, %v", got, err)
	}
	scopes := make([]ConstraintScope, 65)
	for i := range scopes {
		scopes[i] = rows[i].Scope
	}
	if got, err := m.ResolveApproved(pin, m.Digest(), scopes[:64]); err != nil || len(got) != 64 {
		t.Fatalf("64 scopes: %d domains, %v", len(got), err)
	}
	if got, err := m.ResolveApproved(pin, m.Digest(), scopes); got != nil || !errors.Is(err, ErrInvalidCanonicalMapping) {
		t.Fatalf("65 scopes: %v, %v", got, err)
	}
}

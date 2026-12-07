package facility

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestCanonicalMappingResolve(t *testing.T) {
	pin := MappingPin{FacilityID: "site-a", TopologyRevision: "rev-1", TopologyDigest: "sha256:" + strings.Repeat("a", 64)}
	feed := ConstraintScope{Kind: Power, Scope: ScopePowerDomain, ID: "feed"}
	cdu := ConstraintScope{Kind: Cooling, Scope: ScopeCDU, ID: "cdu", SourceID: "source-a"}
	other := ConstraintScope{Kind: Cooling, Scope: ScopeCDU, ID: "cdu", SourceID: "source-b"}
	rows := []MappingEntry{
		{Scope: feed, Domain: Domain{ID: "site-a-feed", Kind: Power}},
		{Scope: cdu, Domain: Domain{ID: "site-a-cdu-a", Kind: Cooling}},
		{Scope: other, Domain: Domain{ID: "site-a-cdu-b", Kind: Cooling}},
	}
	m, err := NewCanonicalMapping(pin, rows)
	if err != nil {
		t.Fatal(err)
	}
	rows[0].Domain.ID = "mutated"
	got, err := m.Resolve(pin, []ConstraintScope{other, feed, cdu})
	want := []Domain{{ID: "site-a-cdu-a", Kind: Cooling}, {ID: "site-a-cdu-b", Kind: Cooling}, {ID: "site-a-feed", Kind: Power}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("resolved=%+v err=%v", got, err)
	}
	for _, tc := range []struct {
		name   string
		pin    MappingPin
		scopes []ConstraintScope
	}{
		{"foreign facility", MappingPin{FacilityID: "site-b", TopologyRevision: pin.TopologyRevision, TopologyDigest: pin.TopologyDigest}, []ConstraintScope{feed, cdu}},
		{"stale revision", MappingPin{FacilityID: pin.FacilityID, TopologyRevision: "rev-0", TopologyDigest: pin.TopologyDigest}, []ConstraintScope{feed, cdu}},
		{"same revision different digest", MappingPin{FacilityID: pin.FacilityID, TopologyRevision: pin.TopologyRevision, TopologyDigest: "sha256:" + strings.Repeat("b", 64)}, []ConstraintScope{feed, cdu}},
		{"unknown source", pin, []ConstraintScope{feed, {Kind: Cooling, Scope: ScopeCDU, ID: "cdu", SourceID: "unknown"}}},
		{"missing source", pin, []ConstraintScope{feed, {Kind: Cooling, Scope: ScopeCDU, ID: "cdu"}}},
		{"duplicate scope", pin, []ConstraintScope{feed, cdu, cdu}},
		{"missing cooling", pin, []ConstraintScope{feed}},
		{"empty", pin, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := m.Resolve(tc.pin, tc.scopes); got != nil || !errors.Is(err, ErrInvalidCanonicalMapping) {
				t.Fatalf("expected fail closed: %+v %v", got, err)
			}
		})
	}
}

func TestCanonicalMappingRejectsInvalidEntries(t *testing.T) {
	pin := MappingPin{FacilityID: "site-a", TopologyRevision: "rev-1", TopologyDigest: "sha256:" + strings.Repeat("a", 64)}
	power := MappingEntry{Scope: ConstraintScope{Kind: Power, Scope: ScopePowerDomain, ID: "feed"}, Domain: Domain{ID: "feed", Kind: Power}}
	cooling := MappingEntry{Scope: ConstraintScope{Kind: Cooling, Scope: ScopeCDU, ID: "cdu", SourceID: "source"}, Domain: Domain{ID: "cdu", Kind: Cooling}}
	for _, tc := range []struct {
		name string
		rows []MappingEntry
	}{
		{"duplicate key", []MappingEntry{power, power, cooling}},
		{"alias collision", []MappingEntry{power, cooling, {Scope: ConstraintScope{Kind: Cooling, Scope: ScopeCoolingDomain, ID: "loop"}, Domain: cooling.Domain}}},
		{"kind mismatch", []MappingEntry{power, {Scope: cooling.Scope, Domain: power.Domain}}},
		{"invalid scope shape", []MappingEntry{power, {Scope: ConstraintScope{Kind: Cooling, Scope: ScopeFacility, ID: "unexpected"}, Domain: cooling.Domain}}},
		{"missing kind", []MappingEntry{power}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := NewCanonicalMapping(pin, tc.rows); got != nil || !errors.Is(err, ErrInvalidCanonicalMapping) {
				t.Fatalf("expected fail closed: %+v %v", got, err)
			}
		})
	}
	if got, err := NewCanonicalMapping(MappingPin{}, []MappingEntry{power, cooling}); got != nil || !errors.Is(err, ErrInvalidCanonicalMapping) {
		t.Fatalf("zero pin accepted: %+v %v", got, err)
	}
	var zero *CanonicalMapping
	if got, err := zero.Resolve(pin, []ConstraintScope{power.Scope, cooling.Scope}); got != nil || !errors.Is(err, ErrInvalidCanonicalMapping) {
		t.Fatalf("nil mapping accepted: %+v %v", got, err)
	}
}

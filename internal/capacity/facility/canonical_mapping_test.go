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

func TestCanonicalMappingApprovedDigest(t *testing.T) {
	pin := MappingPin{FacilityID: "site-a", TopologyRevision: "rev-1", TopologyDigest: "sha256:" + strings.Repeat("a", 64)}
	feed := ConstraintScope{Kind: Power, Scope: ScopePowerDomain, ID: "feed"}
	cdu := ConstraintScope{Kind: Cooling, Scope: ScopeCDU, ID: "cdu", SourceID: "source-a"}
	rows := []MappingEntry{
		{Scope: feed, Domain: Domain{ID: "site-a-feed", Kind: Power}},
		{Scope: cdu, Domain: Domain{ID: "site-a-cdu", Kind: Cooling}},
	}
	build := func(p MappingPin, entries []MappingEntry) *CanonicalMapping {
		t.Helper()
		m, err := NewCanonicalMapping(p, entries)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := build(pin, rows)
	digest := m.Digest()
	if len(digest) != 71 || !strings.HasPrefix(digest, "sha256:") {
		t.Fatalf("invalid digest %q", digest)
	}
	reordered := build(pin, []MappingEntry{rows[1], rows[0]})
	if reordered.Digest() != digest {
		t.Fatal("mapping digest depends on input order")
	}
	want, err := m.Resolve(pin, []ConstraintScope{feed, cdu})
	if err != nil {
		t.Fatal(err)
	}
	got, err := reordered.ResolveApproved(pin, digest, []ConstraintScope{cdu, feed})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("approved mapping=%+v err=%v", got, err)
	}
	resolved, err := reordered.ResolveApprovedEntries(pin, digest, []ConstraintScope{feed, cdu})
	if err != nil || !reflect.DeepEqual(resolved, rows) {
		t.Fatalf("scope-to-domain association changed: %+v %v", resolved, err)
	}
	if resolved, err := reordered.ResolveApprovedEntries(pin, digest, []ConstraintScope{feed, {Kind: Cooling, Scope: ScopeCDU, ID: "cdu", SourceID: "foreign"}}); resolved != nil || !errors.Is(err, ErrInvalidCanonicalMapping) {
		t.Fatalf("foreign CDU association accepted: %+v %v", resolved, err)
	}
	// Changing the destination alone must invalidate the approved mapping,
	// even when the facility, revision and signed topology digest match.
	rows[0].Domain.ID = "different-feed"
	changed := build(pin, rows)
	if m.Digest() != digest || changed.Digest() == digest {
		t.Fatal("mapping content substitution not detected")
	}
	if got, err := changed.ResolveApproved(pin, digest, []ConstraintScope{feed, cdu}); got != nil || !errors.Is(err, ErrInvalidCanonicalMapping) {
		t.Fatalf("substituted mapping accepted: %+v %v", got, err)
	}
	rows[0].Domain.ID = "site-a-feed"
	rows[1].Scope.SourceID = "source-b"
	changed = build(pin, rows)
	if changed.Digest() == digest {
		t.Fatal("CDU source substitution not detected")
	}
	otherPin := pin
	otherPin.FacilityID = "site-b"
	if build(otherPin, rows).Digest() == changed.Digest() {
		t.Fatal("facility identity omitted from digest")
	}
	for _, approval := range []string{"", "sha256:" + strings.Repeat("0", 64)} {
		if got, err := m.ResolveApproved(pin, approval, []ConstraintScope{feed, cdu}); got != nil || !errors.Is(err, ErrInvalidCanonicalMapping) {
			t.Fatalf("missing or wrong approval accepted: %+v %v", got, err)
		}
	}
	var zero CanonicalMapping
	if zero.Digest() != "" {
		t.Fatal("zero mapping has an approval digest")
	}
	if got, err := zero.ResolveApproved(pin, "", []ConstraintScope{feed, cdu}); got != nil || !errors.Is(err, ErrInvalidCanonicalMapping) {
		t.Fatalf("zero mapping accepted: %+v %v", got, err)
	}
}

package observation

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
)

func TestResolveSignedFacilityConstraints(t *testing.T) {
	f := signedJoint(t)
	v, err := f.assess()
	if err != nil {
		t.Fatal(err)
	}
	pin := facility.MappingPin{FacilityID: "dc-1", TopologyRevision: "rev-1", TopologyDigest: f.p.TopologySHA256}
	rows := []facility.MappingEntry{
		{Scope: facility.ConstraintScope{Kind: facility.Power, Scope: facility.ScopeFacility}, Domain: facility.Domain{ID: "p-facility", Kind: facility.Power}},
		{Scope: facility.ConstraintScope{Kind: facility.Power, Scope: facility.ScopeRack, ID: "rack-1"}, Domain: facility.Domain{ID: "p-rack", Kind: facility.Power}},
		{Scope: facility.ConstraintScope{Kind: facility.Power, Scope: facility.ScopePowerDomain, ID: "pdu-a"}, Domain: facility.Domain{ID: "p-a", Kind: facility.Power}},
		{Scope: facility.ConstraintScope{Kind: facility.Power, Scope: facility.ScopePowerDomain, ID: "pdu-b"}, Domain: facility.Domain{ID: "p-b", Kind: facility.Power}},
		{Scope: facility.ConstraintScope{Kind: facility.Cooling, Scope: facility.ScopeFacility}, Domain: facility.Domain{ID: "c-facility", Kind: facility.Cooling}},
		{Scope: facility.ConstraintScope{Kind: facility.Cooling, Scope: facility.ScopeCoolingDomain, ID: "domain-a"}, Domain: facility.Domain{ID: "c-a", Kind: facility.Cooling}},
		{Scope: facility.ConstraintScope{Kind: facility.Cooling, Scope: facility.ScopeCoolingDomain, ID: "domain-b"}, Domain: facility.Domain{ID: "c-b", Kind: facility.Cooling}},
		{Scope: facility.ConstraintScope{Kind: facility.Cooling, Scope: facility.ScopeCDU, ID: "shared", SourceID: "source-shared"}, Domain: facility.Domain{ID: "c-shared", Kind: facility.Cooling}},
		{Scope: facility.ConstraintScope{Kind: facility.Cooling, Scope: facility.ScopeCDU, ID: "local", SourceID: "source-local"}, Domain: facility.Domain{ID: "c-local", Kind: facility.Cooling}},
	}
	m, err := facility.NewCanonicalMapping(pin, rows)
	if err != nil {
		t.Fatal(err)
	}
	want := []facility.Domain{
		{ID: "c-a", Kind: facility.Cooling}, {ID: "c-b", Kind: facility.Cooling},
		{ID: "c-facility", Kind: facility.Cooling}, {ID: "c-local", Kind: facility.Cooling},
		{ID: "c-shared", Kind: facility.Cooling}, {ID: "p-a", Kind: facility.Power},
		{ID: "p-b", Kind: facility.Power}, {ID: "p-facility", Kind: facility.Power},
		{ID: "p-rack", Kind: facility.Power},
	}
	got, err := ResolveSignedFacilityConstraints(f.thermal.now, v, m)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("resolved=%+v err=%v", got, err)
	}
	// Remove each required scope separately, while leaving both kinds present.
	for i := range rows {
		incomplete := append([]facility.MappingEntry{}, rows[:i]...)
		incomplete = append(incomplete, rows[i+1:]...)
		missing, err := facility.NewCanonicalMapping(pin, incomplete)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := ResolveSignedFacilityConstraints(f.thermal.now, v, missing); got != nil || !errors.Is(err, facility.ErrInvalidCanonicalMapping) {
			t.Fatalf("omitted scope %d accepted: %+v %v", i, got, err)
		}
	}
	stale := pin
	stale.TopologyDigest = "sha256:" + strings.Repeat("f", 64)
	wrong, err := facility.NewCanonicalMapping(stale, rows)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ResolveSignedFacilityConstraints(f.thermal.now, v, wrong); got != nil || !errors.Is(err, facility.ErrInvalidCanonicalMapping) {
		t.Fatalf("wrong topology accepted: %+v %v", got, err)
	}
	if got, err := ResolveSignedFacilityConstraints(v.Assessment().ExpiresAt, v, m); got != nil || !errors.Is(err, facility.ErrInvalidCanonicalMapping) {
		t.Fatalf("expired receipt accepted: %+v %v", got, err)
	}
	if got, err := ResolveSignedFacilityConstraints(f.thermal.now, VerifiedFacilityAssessment{}, m); got != nil || !errors.Is(err, facility.ErrInvalidCanonicalMapping) {
		t.Fatalf("zero receipt accepted: %+v %v", got, err)
	}
	if got, err := ResolveSignedFacilityConstraints(f.thermal.now, v, nil); got != nil || !errors.Is(err, facility.ErrInvalidCanonicalMapping) {
		t.Fatalf("nil mapping accepted: %+v %v", got, err)
	}
}

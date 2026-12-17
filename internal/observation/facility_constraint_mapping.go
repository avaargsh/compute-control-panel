package observation

import (
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
)

// ResolveSignedFacilityConstraints derives the complete constraint roster
// from a fresh verified advisory receipt, not a caller-supplied subset.
// It maps identities only: no watts, reservation, qualification, ongoing
// signer authorization or production admission is established here. A
// separately trusted current topology and global placement envelope are
// still required by the authoritative transaction.
func ResolveSignedFacilityConstraints(now time.Time, v VerifiedFacilityAssessment, mapping *facility.CanonicalMapping) ([]facility.Domain, error) {
	pin, scopes, err := SignedFacilityConstraintRoster(now, v)
	if err != nil {
		return nil, err
	}
	return mapping.Resolve(pin, scopes)
}

// SignedFacilityConstraintRoster returns the complete declared constraint
// identity set from a fresh verified receipt. The returned slice is owned by
// the caller. No host-envelope coverage or authority is inferred.
func SignedFacilityConstraintRoster(now time.Time, v VerifiedFacilityAssessment) (facility.MappingPin, []facility.ConstraintScope, error) {
	if !v.FreshAt(now) || !v.Allocation().Valid() {
		return facility.MappingPin{}, nil, facility.ErrInvalidCanonicalMapping
	}
	a := v.Assessment()
	if a.Admitted || a.Power.Admitted || a.Cooling.Admitted ||
		(a.Outcome != FacilityBudgetWithinDeclared && a.Outcome != FacilityBudgetExceeded) ||
		a.Power.FacilityID != a.Cooling.FacilityID || a.Power.TopologyRevision != a.Cooling.TopologyRevision ||
		len(a.Power.Constraints) == 0 || len(a.Cooling.Constraints) == 0 {
		return facility.MappingPin{}, nil, facility.ErrInvalidCanonicalMapping
	}
	pin := facility.MappingPin{
		FacilityID: a.Power.FacilityID, TopologyRevision: a.Power.TopologyRevision,
		TopologyDigest: v.Digests().TopologySHA256,
	}
	scopes := make([]facility.ConstraintScope, 0, len(a.Power.Constraints)+len(a.Cooling.Constraints))
	for _, c := range a.Power.Constraints {
		scope := facility.ConstraintScope{Kind: facility.Power, ID: c.Scope.ID}
		switch c.Scope.Kind {
		case PowerConstraintFacility:
			scope.Scope = facility.ScopeFacility
		case PowerConstraintRack:
			scope.Scope = facility.ScopeRack
		case PowerConstraintDomain:
			scope.Scope = facility.ScopePowerDomain
		default:
			return facility.MappingPin{}, nil, facility.ErrInvalidCanonicalMapping
		}
		scopes = append(scopes, scope)
	}
	for _, c := range a.Cooling.Constraints {
		scope := facility.ConstraintScope{Kind: facility.Cooling}
		switch c.Scope.Kind {
		case ThermalConstraintFacility:
			if c.Scope.DomainID != "" || c.Scope.SourceID != "" || c.Scope.CDUID != "" {
				return facility.MappingPin{}, nil, facility.ErrInvalidCanonicalMapping
			}
			scope.Scope = facility.ScopeFacility
		case ThermalConstraintDomain:
			if c.Scope.SourceID != "" || c.Scope.CDUID != "" {
				return facility.MappingPin{}, nil, facility.ErrInvalidCanonicalMapping
			}
			scope.Scope, scope.ID = facility.ScopeCoolingDomain, c.Scope.DomainID
		case ThermalConstraintCDU:
			if c.Scope.DomainID != "" {
				return facility.MappingPin{}, nil, facility.ErrInvalidCanonicalMapping
			}
			scope.Scope, scope.ID, scope.SourceID = facility.ScopeCDU, c.Scope.CDUID, c.Scope.SourceID
		default:
			return facility.MappingPin{}, nil, facility.ErrInvalidCanonicalMapping
		}
		scopes = append(scopes, scope)
	}
	return pin, scopes, nil
}

package postgres

import (
	"context"
	"database/sql"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/observation"
)

// lockSignedFacilityPlacementCandidate joins the signed roster and approved
// mapping to the same locked administrator envelope. It does not establish
// actual scheduler eligibility, ongoing signer authorization, or write holds.
func lockSignedFacilityPlacementCandidate(ctx context.Context, tx *sql.Tx, p facilityReserveRequest, v observation.VerifiedFacilityAssessment, mapping *facility.CanonicalMapping) (facilityTopologyReceipt, error) {
	approval, err := lockSignedFacilityMappingCandidate(ctx, tx, p, v, mapping)
	if err != nil {
		return facilityTopologyReceipt{}, err
	}
	demands, err := canonicalFacilityDemands(p)
	if err != nil {
		return facilityTopologyReceipt{}, err
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
		return facilityTopologyReceipt{}, err
	}
	pin, scopes, err := observation.SignedFacilityConstraintRoster(now, v)
	if err != nil {
		return facilityTopologyReceipt{}, errFacilityFence
	}
	proof, err := lockFacilityTopologyWithCoverage(ctx, tx, p, v.Allocation().CreateOperationID, demands, func(manifest facilityTopologyManifest) error {
		return checkSignedPlacementCoverage(ctx, tx, v, pin, mapping, manifest)
	})
	if err != nil {
		return facilityTopologyReceipt{}, err
	}
	if err := recheckFacilityMappingApprovalCandidate(ctx, tx, pin, mapping, scopes, approval); err != nil {
		return facilityTopologyReceipt{}, err
	}
	if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
		return facilityTopologyReceipt{}, err
	}
	if !v.FreshAt(now) || !now.Before(proof.validUntil) || !now.Before(approval.validUntil) {
		return facilityTopologyReceipt{}, errFacilityFence
	}
	return proof, nil
}

type signedPlacementHost struct {
	identity hostidentity.ObservationScope
	rack     string
	scopes   []facility.ConstraintScope
}

func checkSignedPlacementCoverage(ctx context.Context, tx *sql.Tx, v observation.VerifiedFacilityAssessment, pin facility.MappingPin, mapping *facility.CanonicalMapping, manifest facilityTopologyManifest) error {
	a := v.Assessment()
	binding := v.Allocation().Scope
	hosts := make(map[string]*signedPlacementHost)
	add := func(h hostidentity.ObservationScope, scope facility.ConstraintScope, rack string) bool {
		if !h.Valid() || h.TenantID != binding.TenantID || h.ProviderID != binding.ProviderID {
			return false
		}
		entry := hosts[h.HostID]
		if entry == nil {
			entry = &signedPlacementHost{identity: h}
			hosts[h.HostID] = entry
		}
		if entry.identity != h || (rack != "" && entry.rack != "" && entry.rack != rack) {
			return false
		}
		if rack != "" {
			entry.rack = rack
		}
		entry.scopes = append(entry.scopes, scope)
		return true
	}
	for _, c := range a.Power.HostCharges {
		s := facility.ConstraintScope{Kind: facility.Power, ID: c.Scope.ID}
		var rack string
		switch c.Scope.Kind {
		case observation.PowerConstraintFacility:
			s.Scope = facility.ScopeFacility
		case observation.PowerConstraintRack:
			s.Scope, rack = facility.ScopeRack, c.Scope.ID
		case observation.PowerConstraintDomain:
			s.Scope = facility.ScopePowerDomain
		default:
			return errFacilityFence
		}
		if !add(c.Host, s, rack) {
			return errFacilityFence
		}
	}
	for _, c := range a.Cooling.HostCharges {
		s := facility.ConstraintScope{Kind: facility.Cooling}
		switch c.Scope.Kind {
		case observation.ThermalConstraintFacility:
			s.Scope = facility.ScopeFacility
		case observation.ThermalConstraintDomain:
			s.Scope, s.ID = facility.ScopeCoolingDomain, c.Scope.DomainID
		case observation.ThermalConstraintCDU:
			s.Scope, s.ID, s.SourceID = facility.ScopeCDU, c.Scope.CDUID, c.Scope.SourceID
		default:
			return errFacilityFence
		}
		if c.RackID == "" || !add(c.Host, s, c.RackID) {
			return errFacilityFence
		}
	}
	if len(hosts) == 0 || len(hosts) != len(manifest.Hosts) {
		return errFacilityFence
	}
	for _, host := range manifest.Hosts {
		entry := hosts[host.HostID]
		if entry == nil || entry.rack == "" || entry.rack != host.RackID {
			return errFacilityFence
		}
		delete(hosts, host.HostID)
		domains, err := mapping.Resolve(pin, entry.scopes)
		if err != nil || len(domains) != len(host.Domains) {
			return errFacilityFence
		}
		want := make(map[facility.Domain]bool, len(domains))
		for _, domain := range domains {
			want[domain] = true
		}
		for _, domain := range host.Domains {
			d := facility.Domain{ID: domain.ID, Kind: domain.Kind}
			if !want[d] {
				return errFacilityFence
			}
			delete(want, d)
		}
		var enrolled bool
		h := entry.identity
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM public.compute_host_identity_bindings b
			JOIN public.compute_providers p ON p.provider_id=b.provider_id AND p.cluster_scope=b.cluster_scope
			WHERE b.host_id=$1 AND b.provider_id=$2 AND b.cluster_scope=$3 AND b.node_uid=$4)`,
			h.HostID, h.ProviderID, h.ClusterScope, h.NodeUID).Scan(&enrolled); err != nil {
			return err
		}
		if !enrolled {
			return errFacilityFence
		}
	}
	return nil
}

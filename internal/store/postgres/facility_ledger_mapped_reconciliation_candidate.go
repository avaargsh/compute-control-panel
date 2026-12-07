package postgres

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/observation"
)

type facilityMappedShadowChargeCandidate struct {
	AllocationID          string
	Scope                 facility.ConstraintScope
	Domain                facility.Domain
	ShadowWatts           int64
	GlobalReceiptWatts    int64
	GlobalAccountingState string // Empty if no receipt for this allocation/domain.
}

type facilityMappedDomainReconciliationCandidate struct {
	Domain             facility.Domain
	Revision           int64
	OperationalWatts   int64
	GlobalHeldWatts    int64
	GlobalUnknownWatts int64
	ShadowHeldWatts    int64
	KnownCombinedWatts int64
	ExcessWatts        int64
}

type facilityMappedReconciliationCandidate struct {
	Pin                    facility.MappingPin
	MappingDigest          string
	ApprovalAuthorityID    string
	ApprovalEvidenceDigest string
	ApprovedAt             time.Time
	ApprovalValidUntil     time.Time
	AsOf                   time.Time
	OtherShadowFacilities  int
	Charges                []facilityMappedShadowChargeCandidate
	Domains                []facilityMappedDomainReconciliationCandidate
}

// previewFacilityMappedReconciliationCandidate is an unmounted operator
// diagnostic, not an admission or migration grant. One read-only snapshot
// includes all global holds in the mapped domains and this facility's legacy
// holds only. Other facilities may also share those domains. No available
// watts or safety/qualification claim is derived, and no overlap is deducted.
func previewFacilityMappedReconciliationCandidate(ctx context.Context, db *sql.DB, facilityID string, mapping *facility.CanonicalMapping) (facilityMappedReconciliationCandidate, error) {
	fail := func(err error) (facilityMappedReconciliationCandidate, error) {
		return facilityMappedReconciliationCandidate{}, err
	}
	if ctx == nil || db == nil || facilityID == "" || mapping.Digest() == "" {
		return fail(errFacilityFence)
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback()
	out := facilityMappedReconciliationCandidate{Pin: facility.MappingPin{FacilityID: facilityID}}
	var revokedAt sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT topology_revision,topology_digest,mapping_digest,authority_id,approval_evidence_digest,
		approved_at,valid_until,revoked_at,transaction_timestamp() FROM public.compute_facility_mapping_approvals
		WHERE facility_id=$1`, facilityID).Scan(&out.Pin.TopologyRevision, &out.Pin.TopologyDigest,
		&out.MappingDigest, &out.ApprovalAuthorityID, &out.ApprovalEvidenceDigest, &out.ApprovedAt, &out.ApprovalValidUntil, &revokedAt, &out.AsOf)
	if errors.Is(err, sql.ErrNoRows) {
		return fail(errFacilityFence)
	}
	if err != nil {
		return fail(err)
	}
	if revokedAt.Valid || out.AsOf.Before(out.ApprovedAt) || !out.AsOf.Before(out.ApprovalValidUntil) || out.MappingDigest != mapping.Digest() {
		return fail(errFacilityFence)
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(DISTINCT facility_id) FROM ccp_thermal_shadow_candidate.reservations
		WHERE facility_id<>$1`, facilityID).Scan(&out.OtherShadowFacilities); err != nil {
		return fail(err)
	}
	// Enumerate every legacy hold, including expired and terminal lifecycle
	// states. LEFT JOIN avoids silently losing a damaged authority binding.
	rows, err := tx.QueryContext(ctx, `SELECT h.tenant_id,h.workload_id,h.allocation_id,h.provider_id,w.project_id,a.pool_id
		FROM ccp_thermal_shadow_candidate.reservations h
		LEFT JOIN public.compute_workloads w ON w.tenant_id=h.tenant_id AND w.workload_id=h.workload_id
		LEFT JOIN public.compute_allocations a ON a.allocation_id=h.allocation_id AND a.tenant_id=h.tenant_id
		AND a.workload_id=h.workload_id AND a.provider_id=h.provider_id
		WHERE h.facility_id=$1 ORDER BY h.allocation_id COLLATE "C"`, facilityID)
	if err != nil {
		return fail(err)
	}
	var scopes []observation.ThermalAllocationScope
	for rows.Next() {
		var scope observation.ThermalAllocationScope
		if err := rows.Scan(&scope.TenantID, &scope.WorkloadID, &scope.AllocationID, &scope.ProviderID, &scope.ProjectID, &scope.PoolID); err != nil {
			rows.Close()
			return fail(err)
		}
		scopes = append(scopes, scope)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return fail(err)
	}
	if len(scopes) == 0 {
		return fail(errFacilityFence)
	}
	domains := make(map[facility.Domain]int64)
	for _, scope := range scopes {
		h, err := inspectFacilityShadowHold(ctx, tx, scope, facilityID)
		if err != nil {
			return fail(err)
		}
		if !h.Cooling.Held || h.Cooling.TopologyRevision != out.Pin.TopologyRevision || h.Digests.TopologySHA256 != out.Pin.TopologyDigest {
			return fail(errFacilityFence)
		}
		var roster []facility.ConstraintScope
		var watts []int64
		for _, charge := range h.PowerCharges {
			roster = append(roster, facility.ConstraintScope{Kind: facility.Power, Scope: facility.ScopeKind(charge.Scope.Kind), ID: charge.Scope.ID})
			watts = append(watts, charge.Watts)
		}
		for _, charge := range h.CoolingCharges {
			id := charge.Scope.DomainID
			if charge.Scope.Kind == observation.ThermalConstraintCDU {
				id = charge.Scope.CDUID
			}
			roster = append(roster, facility.ConstraintScope{Kind: facility.Cooling, Scope: facility.ScopeKind(charge.Scope.Kind), ID: id, SourceID: charge.Scope.SourceID})
			watts = append(watts, charge.Watts)
		}
		entries, err := mapping.ResolveApprovedEntries(out.Pin, out.MappingDigest, roster)
		if err != nil {
			return fail(errFacilityFence)
		}
		for i, entry := range entries {
			if watts[i] <= 0 || watts[i] > math.MaxInt64-domains[entry.Domain] {
				return fail(errFacilityFence)
			}
			domains[entry.Domain] += watts[i]
			charge := facilityMappedShadowChargeCandidate{AllocationID: scope.AllocationID, Scope: entry.Scope, Domain: entry.Domain, ShadowWatts: watts[i]}
			err := tx.QueryRowContext(ctx, `SELECT watts,accounting_state FROM public.compute_facility_capacity_accounting
				WHERE allocation_id=$1 AND domain_id=$2 AND kind=$3`, scope.AllocationID, entry.Domain.ID, entry.Domain.Kind).
				Scan(&charge.GlobalReceiptWatts, &charge.GlobalAccountingState)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fail(err)
			}
			out.Charges = append(out.Charges, charge)
		}
	}
	for domain, held := range domains {
		d := facilityMappedDomainReconciliationCandidate{Domain: domain, ShadowHeldWatts: held}
		err := tx.QueryRowContext(ctx, `SELECT revision,operational_watts,
			COALESCE((SELECT sum(watts) FROM public.compute_facility_capacity_accounting a
			 WHERE a.domain_id=b.domain_id AND a.kind=b.kind AND accounting_state<>'RELEASED'),0)::bigint,
			COALESCE((SELECT sum(watts) FROM public.compute_facility_capacity_accounting a
			 WHERE a.domain_id=b.domain_id AND a.kind=b.kind AND accounting_state='UNKNOWN'),0)::bigint
			FROM public.compute_facility_capacity_domains b WHERE domain_id=$1 AND kind=$2`, domain.ID, domain.Kind).
			Scan(&d.Revision, &d.OperationalWatts, &d.GlobalHeldWatts, &d.GlobalUnknownWatts)
		if errors.Is(err, sql.ErrNoRows) {
			return fail(errFacilityFence)
		}
		if err != nil {
			return fail(err)
		}
		if d.GlobalHeldWatts < 0 || held > math.MaxInt64-d.GlobalHeldWatts {
			return fail(errFacilityFence)
		}
		d.KnownCombinedWatts = held + d.GlobalHeldWatts
		d.ExcessWatts = max(0, d.KnownCombinedWatts-d.OperationalWatts)
		out.Domains = append(out.Domains, d)
	}
	slices.SortFunc(out.Domains, func(a, b facilityMappedDomainReconciliationCandidate) int {
		if n := strings.Compare(a.Domain.ID, b.Domain.ID); n != 0 {
			return n
		}
		return strings.Compare(string(a.Domain.Kind), string(b.Domain.Kind))
	})
	slices.SortFunc(out.Charges, func(a, b facilityMappedShadowChargeCandidate) int {
		if n := strings.Compare(a.AllocationID, b.AllocationID); n != 0 {
			return n
		}
		if n := strings.Compare(a.Domain.ID, b.Domain.ID); n != 0 {
			return n
		}
		return strings.Compare(string(a.Domain.Kind), string(b.Domain.Kind))
	})
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return out, nil
}

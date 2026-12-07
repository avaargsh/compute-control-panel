package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
)

// An administrator-supplied pre-placement envelope, not an inventory or a
// physical binding authority. Every possible host must be covered. Full
// workload bounds are charged once per distinct domain, even when hosts share
// a circuit/CDU. This deliberately over-reserves until placement is proven.
type facilityTopologyDomain struct {
	ID   string                  `json:"domain_id"`
	Kind facility.ConstraintKind `json:"kind"`
}

type facilityTopologyHost struct {
	HostID  string                   `json:"host_id"`
	RackID  string                   `json:"rack_id"`
	Domains []facilityTopologyDomain `json:"domains"`
}

type facilityTopologyManifest struct {
	PowerWatts   int64                  `json:"power_watts"`
	CoolingWatts int64                  `json:"cooling_watts"`
	Hosts        []facilityTopologyHost `json:"hosts"`
}

type facilityTopologyReceipt struct {
	revision               int64
	digest, manifestDigest string
	manifestJSON           string
	validUntil             time.Time
}

func (r facilityTopologyReceipt) same(other facilityTopologyReceipt) bool {
	return r.revision == other.revision && r.digest == other.digest &&
		r.manifestDigest == other.manifestDigest && r.validUntil.Equal(other.validUntil)
}

func lockFacilityTopology(ctx context.Context, tx *sql.Tx, p facilityReserveRequest, createID string, demands []facilityDemand) (facilityTopologyReceipt, error) {
	return lockFacilityTopologyWithCoverage(ctx, tx, p, createID, demands, nil)
}

// The optional validator receives the exact typed manifest while its row
// remains locked. Existing global ledger callers retain their behavior.
func lockFacilityTopologyWithCoverage(ctx context.Context, tx *sql.Tx, p facilityReserveRequest, createID string, demands []facilityDemand, validate func(facilityTopologyManifest) error) (facilityTopologyReceipt, error) {
	var proof facilityTopologyReceipt
	var manifest facilityTopologyManifest
	var raw []byte
	var state string
	err := tx.QueryRowContext(ctx, `SELECT e.topology_revision,e.evidence_digest,e.valid_until,e.state,e.power_watts,e.cooling_watts,e.hosts
		FROM public.compute_facility_placement_envelopes e JOIN public.compute_workloads w
		ON w.workload_id=e.workload_id AND w.tenant_id=e.tenant_id AND w.request_digest=e.request_digest
		WHERE e.allocation_id=$1 AND e.workload_id=$2 AND e.tenant_id=$3 AND e.provider_id=$4
		AND e.pool_id=$5 AND e.desired_generation=$6 AND e.create_operation_id=$7 FOR UPDATE OF e`,
		p.AllocationID, p.WorkloadID, p.TenantID, p.ProviderID, p.PoolID, p.Generation, createID).
		Scan(&proof.revision, &proof.digest, &proof.validUntil, &state, &manifest.PowerWatts, &manifest.CoolingWatts, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return facilityTopologyReceipt{}, errFacilityFence
	}
	if err != nil {
		return facilityTopologyReceipt{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if state != "ACTIVE" || proof.revision <= 0 || !validSHA256Digest(proof.digest) ||
		manifest.PowerWatts <= 0 || manifest.CoolingWatts <= 0 ||
		decoder.Decode(&manifest.Hosts) != nil || len(manifest.Hosts) == 0 || len(manifest.Hosts) > 64 {
		return facilityTopologyReceipt{}, errFacilityFence
	}
	seen := make(map[string]bool)
	union := make(map[facility.Domain]int64)
	for _, host := range manifest.Hosts {
		if !outboxLabel(host.HostID) || strings.ContainsRune(host.HostID, 0) || !outboxLabel(host.RackID) ||
			strings.ContainsRune(host.RackID, 0) || seen[host.HostID] || len(host.Domains) > 64 {
			return facilityTopologyReceipt{}, errFacilityFence
		}
		seen[host.HostID] = true
		var enrolled bool
		// HostIdentity is immutable. A host merely claimed by the caller or
		// belonging to another provider/cluster cannot establish coverage.
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM public.compute_host_identity_bindings b
			JOIN public.compute_providers p ON p.provider_id=b.provider_id AND p.cluster_scope=b.cluster_scope
			WHERE b.host_id=$1 AND b.provider_id=$2)`, host.HostID, p.ProviderID).Scan(&enrolled); err != nil {
			return facilityTopologyReceipt{}, err
		}
		if !enrolled {
			return facilityTopologyReceipt{}, errFacilityFence
		}
		perHost := make(map[facility.Domain]bool)
		var power, cooling bool
		for _, d := range host.Domains {
			domain := facility.Domain{ID: d.ID, Kind: d.Kind}
			if !outboxLabel(d.ID) || strings.ContainsRune(d.ID, 0) || perHost[domain] {
				return facilityTopologyReceipt{}, errFacilityFence
			}
			perHost[domain] = true
			switch d.Kind {
			case facility.Power:
				power = true
				union[domain] = manifest.PowerWatts
			case facility.Cooling:
				cooling = true
				union[domain] = manifest.CoolingWatts
			default:
				return facilityTopologyReceipt{}, errFacilityFence
			}
		}
		if !power || !cooling || len(union) > 64 {
			return facilityTopologyReceipt{}, errFacilityFence
		}
	}
	if len(union) != len(demands) {
		return facilityTopologyReceipt{}, errFacilityFence
	}
	for _, d := range demands {
		if union[d.Domain] != d.Watts {
			return facilityTopologyReceipt{}, errFacilityFence
		}
	}
	if validate != nil {
		if err := validate(manifest); err != nil {
			return facilityTopologyReceipt{}, err
		}
	}
	// Hash the decoded, typed snapshot, including order, rack/host membership
	// and both bounds. Any change requires a fresh proof, not just equal totals.
	canonical, err := json.Marshal(manifest)
	if err != nil {
		return facilityTopologyReceipt{}, err
	}
	hash := sha256.Sum256(canonical)
	proof.manifestDigest = "sha256:" + hex.EncodeToString(hash[:])
	proof.manifestJSON = string(canonical)
	return proof, nil
}

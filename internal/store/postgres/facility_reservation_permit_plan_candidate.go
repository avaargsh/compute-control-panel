package postgres

import (
	"encoding/json"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/observation"
)

// An independently issued plan contains every immutable receipt field that
// is not already bound by the permit's identity/CREATE/request digest.
// It deliberately excludes reserved_at, lifecycle state and capacity totals:
// the consumer must obtain those from current database time and accounting.
type facilityPermitDomainPlanCandidate struct {
	DomainID                    string                  `json:"domain_id"`
	Kind                        facility.ConstraintKind `json:"kind"`
	DomainRevision              int64                   `json:"domain_revision"`
	Watts                       int64                   `json:"watts"`
	EvidenceDigest              string                  `json:"evidence_digest"`
	EvidenceValidUntil          time.Time               `json:"evidence_valid_until"`
	QualificationEvidenceType   string                  `json:"qualification_evidence_type"`
	QualificationRevision       int64                   `json:"qualification_revision"`
	QualificationEvidenceDigest string                  `json:"qualification_evidence_digest"`
	QualificationValidUntil     time.Time               `json:"qualification_valid_until"`
	QualificationWatts          int64                   `json:"qualification_watts"`
	TopologyRevision            int64                   `json:"topology_revision"`
	TopologyEvidenceDigest      string                  `json:"topology_evidence_digest"`
	TopologyValidUntil          time.Time               `json:"topology_valid_until"`
	TopologyManifestDigest      string                  `json:"topology_manifest_digest"`
	TelemetryMode               string                  `json:"telemetry_mode"`
	TelemetrySourceID           string                  `json:"telemetry_source_id"`
	TelemetryKeyDigest          string                  `json:"telemetry_key_digest"`
	TelemetryObservedAt         *time.Time              `json:"telemetry_observed_at"`
	TelemetrySignatureDigest    string                  `json:"telemetry_signature_digest"`
	RatedWatts                  int64                   `json:"rated_watts"`
	OperationalWatts            int64                   `json:"operational_watts"`
	SafetyMarginWatts           int64                   `json:"safety_margin_watts"`
	UnmanagedWatts              *int64                  `json:"unmanaged_watts"`
	ActualManagedWatts          *int64                  `json:"actual_managed_watts"`
}

type facilityPermitReceiptPlanCandidate struct {
	Version      string                               `json:"version"`
	Binding      observation.ThermalAllocationBinding `json:"binding"`
	OwnerService string                               `json:"owner_service"`
	ResourceType string                               `json:"resource_type"`
	ResourceID   string                               `json:"resource_id"`
	Placement    json.RawMessage                      `json:"placement"`
	Approval     facilityStoredApproval               `json:"approval"`
	Domains      []facilityPermitDomainPlanCandidate  `json:"domains"`
}

// Both the verifier and the private Go consumer construct this plan from
// independently loaded, locked evidence, not input JSON supplied by a writer.
// The plan is an attestation, not permission to bypass current capacity checks.
func facilityReservationReceiptPlanCandidate(p facilityReserveRequest, binding observation.ThermalAllocationBinding, demands []facilityDemand, locked []facilityLockedDomain, topology facilityTopologyReceipt, approval facilityStoredApproval) (string, error) {
	if len(demands) == 0 || len(demands) > 64 || len(demands) != len(locked) || !binding.Valid() || !json.Valid([]byte(topology.manifestJSON)) {
		return "", errFacilityFence
	}
	plan := facilityPermitReceiptPlanCandidate{
		Version:      "ccp-facility-reservation-plan-v1",
		Binding:      binding,
		OwnerService: p.Service,
		ResourceType: p.ResourceType,
		ResourceID:   p.ResourceID,
		Placement:    json.RawMessage(topology.manifestJSON),
		Approval:     approval,
		Domains:      make([]facilityPermitDomainPlanCandidate, len(demands)),
	}
	for i, d := range demands {
		l := locked[i]
		if l.snapshot.Domain != d.Domain || l.snapshot.Revision != d.Revision {
			return "", errFacilityFence
		}
		pin := l.telemetry.pin()
		var observedAt *time.Time
		if pin.mode == "SIGNED" {
			if l.telemetryObservedAt.IsZero() || !validSHA256Digest(l.telemetrySignatureDigest) {
				return "", errFacilityFence
			}
			at := l.telemetryObservedAt.UTC()
			observedAt = &at
		}
		plan.Domains[i] = facilityPermitDomainPlanCandidate{
			DomainID: d.Domain.ID, Kind: d.Domain.Kind, DomainRevision: d.Revision, Watts: d.Watts,
			EvidenceDigest: l.digest, EvidenceValidUntil: l.validUntil.UTC(),
			QualificationEvidenceType: l.qualificationEvidenceType, QualificationRevision: l.qualification.revision,
			QualificationEvidenceDigest: l.qualification.digest, QualificationValidUntil: l.qualification.validUntil.UTC(),
			QualificationWatts: l.qualification.watts,
			TopologyRevision:   topology.revision, TopologyEvidenceDigest: topology.digest,
			TopologyValidUntil: topology.validUntil.UTC(), TopologyManifestDigest: topology.manifestDigest,
			TelemetryMode: pin.mode, TelemetrySourceID: pin.id, TelemetryKeyDigest: pin.keyDigest,
			TelemetryObservedAt: observedAt, TelemetrySignatureDigest: l.telemetrySignatureDigest,
			RatedWatts: l.snapshot.RatedWatts, OperationalWatts: l.snapshot.OperationalWatts,
			SafetyMarginWatts: l.snapshot.SafetyMarginWatts,
			UnmanagedWatts:    l.snapshot.UnmanagedWatts, ActualManagedWatts: l.snapshot.ActualManagedWatts,
		}
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

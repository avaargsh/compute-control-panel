package postgres

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/operation"
)

var (
	errFacilityFence    = errors.New("facility reservation scope or revision is not current")
	errFacilityCapacity = errors.New("facility capacity unavailable or unproven")
)

type facilityDemand struct {
	Domain   facility.Domain
	Revision int64
	Watts    int64
}

type facilityReserveRequest struct {
	TenantID, ProjectID, Service, ResourceType, ResourceID string
	WorkloadID, AllocationID, ProviderID, PoolID           string
	Generation                                             int64
	Demands                                                []facilityDemand
}

func canonicalFacilityDemands(p facilityReserveRequest) ([]facilityDemand, error) {
	for _, id := range []string{p.TenantID, p.ProjectID, p.Service, p.ResourceType, p.ResourceID,
		p.WorkloadID, p.AllocationID, p.ProviderID, p.PoolID} {
		if !outboxLabel(id) || strings.ContainsRune(id, 0) {
			return nil, errFacilityFence
		}
	}
	if p.Generation <= 0 || len(p.Demands) == 0 || len(p.Demands) > 64 {
		return nil, errFacilityFence
	}
	demands := slices.Clone(p.Demands)
	for _, d := range demands {
		if !outboxLabel(d.Domain.ID) || strings.ContainsRune(d.Domain.ID, 0) ||
			(d.Domain.Kind != facility.Power && d.Domain.Kind != facility.Cooling) || d.Revision <= 0 || d.Watts <= 0 {
			return nil, errFacilityFence
		}
	}
	slices.SortFunc(demands, func(a, b facilityDemand) int {
		if n := strings.Compare(a.Domain.ID, b.Domain.ID); n != 0 {
			return n
		}
		return strings.Compare(string(a.Domain.Kind), string(b.Domain.Kind))
	})
	for i := 1; i < len(demands); i++ {
		if demands[i-1].Domain == demands[i].Domain {
			return nil, errFacilityFence
		}
	}
	return demands, nil
}

// facilityReservationDemandSetDigest binds all requested physical domain
// identities, revisions and watts, independently of request ordering. It does
// not confer authority to reserve capacity.
func facilityReservationDemandSetDigest(p facilityReserveRequest) (string, error) {
	demands, err := canonicalFacilityDemands(p)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(struct {
		Version string
		Demands []facilityDemand
	}{
		Version: "ccp-facility-demand-set-v1",
		Demands: demands,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// Qualification is an independent, administrator-supplied candidate receipt.
// Labels are not proof of actual facility readiness. The unmounted ledger
// accepts only a qualified site receipt labeled REAL, never caller opt-ins
// for LAB or SIMULATED claims. Qualification issuance is outside this path.
type facilityQualificationReceipt struct {
	revision   int64
	digest     string
	validUntil time.Time
	watts      int64
}

func (q facilityQualificationReceipt) same(other facilityQualificationReceipt) bool {
	return q.revision == other.revision && q.digest == other.digest &&
		q.watts == other.watts && q.validUntil.Equal(other.validUntil)
}

type facilityLockedDomain struct {
	snapshot                  facility.BudgetSnapshot
	digest                    string
	validUntil                time.Time
	qualificationState        string
	qualificationEvidenceType string
	qualification             facilityQualificationReceipt
	telemetry                 facilityTelemetrySource
}

func lockFacilityDomain(ctx context.Context, tx *sql.Tx, d facilityDemand) (facilityLockedDomain, error) {
	var l facilityLockedDomain
	var unmanaged, actual, qualificationRevision sql.NullInt64
	var qualificationType, qualificationDigest sql.NullString
	var qualificationUntil sql.NullTime
	l.snapshot.Domain = d.Domain
	err := tx.QueryRowContext(ctx, `SELECT revision,rated_watts,qualified_watts,operational_watts,
		safety_margin_watts,unmanaged_watts,actual_managed_watts,evidence_digest,valid_until,
		qualification_state,qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until,
		telemetry_mode
		FROM public.compute_facility_capacity_domains WHERE domain_id=$1 AND kind=$2 FOR UPDATE`,
		d.Domain.ID, d.Domain.Kind).Scan(&l.snapshot.Revision, &l.snapshot.RatedWatts, &l.snapshot.QualifiedWatts,
		&l.snapshot.OperationalWatts, &l.snapshot.SafetyMarginWatts, &unmanaged, &actual, &l.digest, &l.validUntil,
		&l.qualificationState, &qualificationType, &qualificationRevision, &qualificationDigest, &qualificationUntil,
		&l.telemetry.mode)
	if err != nil {
		return facilityLockedDomain{}, err
	}
	// The same lock is used for release, which must not be blocked by
	// missing, expired or revoked qualification. Only new holds check it.
	l.qualificationEvidenceType = qualificationType.String
	l.qualification = facilityQualificationReceipt{
		revision: qualificationRevision.Int64, digest: qualificationDigest.String,
		validUntil: qualificationUntil.Time, watts: l.snapshot.QualifiedWatts,
	}
	if unmanaged.Valid {
		l.snapshot.UnmanagedWatts = &unmanaged.Int64
	}
	if actual.Valid {
		l.snapshot.ActualManagedWatts = &actual.Int64
	}
	return l, nil
}

type facilityAllocationScope struct {
	generation, observedGeneration     int64
	workloadVersion, allocationVersion int64
	state, workloadPhase, phase        string
	latest                             sql.NullString
}

func lockFacilityAllocation(ctx context.Context, tx *sql.Tx, p facilityReserveRequest) (facilityAllocationScope, error) {
	var s facilityAllocationScope
	err := tx.QueryRowContext(ctx, `SELECT desired_generation,observed_generation,desired_state,observed_phase,latest_allocation_id,version
		FROM public.compute_workloads WHERE tenant_id=$1 AND project_id=$2 AND workload_id=$3
		AND owner_service=$4 AND owner_resource_type=$5 AND owner_resource_id=$6 FOR UPDATE`,
		p.TenantID, p.ProjectID, p.WorkloadID, p.Service, p.ResourceType, p.ResourceID).Scan(&s.generation, &s.observedGeneration, &s.state, &s.workloadPhase, &s.latest, &s.workloadVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return facilityAllocationScope{}, errFacilityFence
	}
	if err != nil {
		return facilityAllocationScope{}, err
	}
	err = tx.QueryRowContext(ctx, `SELECT phase,version FROM public.compute_allocations WHERE allocation_id=$1
		AND workload_id=$2 AND tenant_id=$3 AND provider_id=$4 AND pool_id=$5 AND desired_generation=$6 FOR UPDATE`,
		p.AllocationID, p.WorkloadID, p.TenantID, p.ProviderID, p.PoolID, p.Generation).Scan(&s.phase, &s.allocationVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return facilityAllocationScope{}, errFacilityFence
	}
	if err != nil {
		return facilityAllocationScope{}, err
	}
	return s, nil
}

func (s facilityAllocationScope) current(p facilityReserveRequest) bool {
	return s.generation == p.Generation && s.state == "ACTIVE" && s.latest.Valid && s.latest.String == p.AllocationID
}

// Only the durable initial acceptance can identify the CREATE that owns
// this reservation. A low-level CreateOperation is not acceptance authority.
// NOWAIT avoids a lock cycle with operation writers that lock Operation
// before Workload; a busy row rolls back this candidate transaction.
func lockFacilityAcceptedCreate(ctx context.Context, tx *sql.Tx, p facilityReserveRequest) (operation.Operation, error) {
	o, err := scanOperation(tx.QueryRowContext(ctx, "SELECT "+operationColumns+" FROM public.compute_operations WHERE "+
		"tenant_id=$1 AND workload_id=$2 AND allocation_id=$3 AND provider_id=$4 AND desired_generation=$5 "+
		"AND operation_kind='CREATE' AND compute_operation_id=(SELECT payload->>'operation_id' "+
		"FROM public.compute_outbox_events WHERE producer=$6 AND tenant_id=$1 AND aggregate_type='compute_workload' "+
		"AND aggregate_id=$2 AND aggregate_version=1 AND event_type=$7 AND payload->>'allocation_id'=$3 "+
		"AND payload->>'workload_id'=$2 AND payload->>'desired_generation'=($5::bigint)::text) FOR UPDATE NOWAIT",
		p.TenantID, p.WorkloadID, p.AllocationID, p.ProviderID, p.Generation, producerName, workloadAcceptedV1))
	if errors.Is(err, sql.ErrNoRows) {
		return operation.Operation{}, errFacilityFence
	}
	return o, err
}

type facilityReceipt struct {
	signedApproval      string
	signedRequestDigest string
	digest              string
	validUntil          time.Time
	qualification       facilityQualificationReceipt
	topology            facilityTopologyReceipt
	telemetry           facilityTelemetryPin
	commitRevision      int64
	commitDigest        string
	commitValidUntil    time.Time
}

func readFacilityReceipts(ctx context.Context, tx *sql.Tx, p facilityReserveRequest) ([]facilityDemand, map[facility.Domain]facilityReceipt, string, string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT domain_id,kind,domain_revision,watts,state,evidence_digest,evidence_valid_until,create_operation_id,
		qualification_revision,qualification_evidence_digest,qualification_valid_until,qualification_watts,
		topology_revision,topology_evidence_digest,topology_valid_until,topology_manifest_digest,
		telemetry_mode,telemetry_source_id,telemetry_key_digest,COALESCE(signed_request_digest,''),COALESCE(signed_approval_receipt::text,''),
		COALESCE(commit_domain_revision,0),COALESCE(commit_evidence_digest,''),commit_evidence_valid_until
		FROM public.compute_facility_capacity_reservations WHERE allocation_id=$1 AND tenant_id=$2`, p.AllocationID, p.TenantID)
	if err != nil {
		return nil, nil, "", "", err
	}
	var existing []facilityDemand
	receipts := make(map[facility.Domain]facilityReceipt)
	var existingState, boundCreate string
	for rows.Next() {
		var d facilityDemand
		var state, createID string
		var proof facilityReceipt
		var commitUntil sql.NullTime
		if err := rows.Scan(&d.Domain.ID, &d.Domain.Kind, &d.Revision, &d.Watts, &state, &proof.digest, &proof.validUntil, &createID,
			&proof.qualification.revision, &proof.qualification.digest, &proof.qualification.validUntil, &proof.qualification.watts,
			&proof.topology.revision, &proof.topology.digest, &proof.topology.validUntil, &proof.topology.manifestDigest,
			&proof.telemetry.mode, &proof.telemetry.id, &proof.telemetry.keyDigest, &proof.signedRequestDigest, &proof.signedApproval,
			&proof.commitRevision, &proof.commitDigest, &commitUntil); err != nil {
			rows.Close()
			return nil, nil, "", "", err
		}
		proof.commitValidUntil = commitUntil.Time
		if (state != "RESERVED" && state != "COMMITTED") || (existingState != "" && (state != existingState || createID != boundCreate)) {
			rows.Close()
			return nil, nil, "", "", errFacilityFence
		}
		existingState, boundCreate = state, createID
		receipts[d.Domain] = proof
		existing = append(existing, d)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, nil, "", "", err
	}
	if len(existing) == 0 {
		return nil, receipts, "", "", nil
	}
	p.Demands = existing
	sorted, err := canonicalFacilityDemands(p)
	return sorted, receipts, existingState, boundCreate, err
}

// reserveFacilityCandidate is deliberately unmounted and uses only a dedicated
// administrative candidate database in CI. It records RESERVED accounting
// entries; it does not admit, start, update or release any Workload/Allocation.
// Lock order: Workload -> Allocation -> accepted CREATE (NOWAIT) ->
// topology envelope -> sorted domains. Domain sums are read in new READ COMMITTED statements after locking,
// so different tenants cannot each reserve the same physical headroom.
func (r *Repository) reserveFacilityCandidate(ctx context.Context, p facilityReserveRequest) (bool, error) {
	return r.reserveOrCommitFacilityCandidate(ctx, p, false)
}

// commitFacilityCandidate promotes the entire exact reserved demand set.
// This is an unmounted accounting rehearsal, NOT an admission grant,
// Kueue status update, qualification authority or provider dispatch.
func (r *Repository) commitFacilityCandidate(ctx context.Context, p facilityReserveRequest) (bool, error) {
	return r.reserveOrCommitFacilityCandidate(ctx, p, true)
}

func (r *Repository) reserveOrCommitFacilityCandidate(ctx context.Context, p facilityReserveRequest, commit bool) (bool, error) {
	return r.reserveOrCommitFacilityWithSignedCandidate(ctx, p, commit, nil)
}

type facilitySignedReservation struct {
	evidence     observation.VerifiedFacilityAssessment
	mapping      *facility.CanonicalMapping
	permitID     string
	recoveryOnly bool
}

// signedFacilityRequestDigest binds a non-actuating replay to the exact
// verified declaration and approved mapping content, not only equal watts.
// It is NOT a durable approval receipt or a new admission authorization.
func signedFacilityRequestDigest(s *facilitySignedReservation) (string, error) {
	if s == nil {
		return "", nil
	}
	binding, digests := s.evidence.Allocation(), s.evidence.Digests()
	if !binding.Valid() {
		return "", errFacilityFence
	}
	for _, digest := range []string{s.mapping.Digest(), digests.TopologySHA256, digests.PowerBudgetSHA256,
		digests.PowerDemandSHA256, digests.CoolingBudgetSHA256, digests.CoolingDemandSHA256} {
		if !validSHA256Digest(digest) {
			return "", errFacilityFence
		}
	}
	payload, err := json.Marshal(struct {
		Version string
		Binding observation.ThermalAllocationBinding
		Digests observation.FacilityEvidenceDigests
		Mapping string
	}{
		Version: "ccp-facility-signed-request-v1",
		Binding: binding,
		Digests: digests,
		Mapping: s.mapping.Digest(),
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// facilityStoredApproval preserves the actual locked administrative
// approval for historical attribution, not current signer authorization.
type facilityStoredApproval struct {
	Version          string                                   `json:"version"`
	FacilityID       string                                   `json:"facility_id"`
	TopologyRevision string                                   `json:"topology_revision"`
	TopologyDigest   string                                   `json:"topology_digest"`
	MappingDigest    string                                   `json:"mapping_digest"`
	AuthorityID      string                                   `json:"authority_id"`
	EvidenceDigest   string                                   `json:"evidence_digest"`
	ApprovedAt       time.Time                                `json:"approved_at"`
	ValidUntil       time.Time                                `json:"valid_until"`
	Signers          [4]observation.FacilitySignerAttribution `json:"signers"`
}

func (p facilitySignedPlacementReceipt) storedApproval(v observation.VerifiedFacilityAssessment) facilityStoredApproval {
	return facilityStoredApproval{
		Version: "ccp-facility-approval-receipt-v1", FacilityID: p.pin.FacilityID,
		TopologyRevision: p.pin.TopologyRevision, TopologyDigest: p.pin.TopologyDigest,
		MappingDigest: p.approval.digest, AuthorityID: p.approval.authority,
		EvidenceDigest: p.approval.evidence, ApprovedAt: p.approval.approvedAt.UTC(),
		ValidUntil: p.approval.validUntil.UTC(), Signers: v.SignerAttributions(),
	}
}

func (a facilityStoredApproval) matches(s *facilitySignedReservation) bool {
	if s == nil {
		return false
	}
	v := s.evidence.Assessment()
	d := s.evidence.Digests()
	payloads := [4]string{d.PowerBudgetSHA256, d.PowerDemandSHA256, d.CoolingBudgetSHA256, d.CoolingDemandSHA256}
	roles := [4]string{"power-budget", "power-demand", "cooling-budget", "cooling-demand"}
	if a.Signers != s.evidence.SignerAttributions() {
		return false
	}
	for i, signer := range a.Signers {
		if signer.Role != roles[i] || !outboxLabel(signer.AuthorityID) || !outboxLabel(signer.KeyID) ||
			signer.PayloadSHA256 != payloads[i] || !validSHA256Digest(signer.PublicKeySHA256) ||
			!validSHA256Digest(signer.SignatureSHA256) {
			return false
		}
	}
	return a.Version == "ccp-facility-approval-receipt-v1" &&
		a.FacilityID == v.Power.FacilityID && a.TopologyRevision == v.Power.TopologyRevision &&
		a.TopologyDigest == s.evidence.Digests().TopologySHA256 && a.MappingDigest == s.mapping.Digest() &&
		outboxLabel(a.AuthorityID) && validSHA256Digest(a.EvidenceDigest) &&
		!a.ApprovedAt.IsZero() && a.ApprovedAt.Before(a.ValidUntil)
}

// reserveSignedFacilityCandidate rehearses one signed reservation writer.
// It uses the existing global ledger transaction, not shadow accounting.
// Legacy fixture entrypoints remain for negative controls; no production
// admission, signed commitment or release contract is established here.
func (r *Repository) reserveSignedFacilityCandidate(ctx context.Context, p facilityReserveRequest, v observation.VerifiedFacilityAssessment, mapping *facility.CanonicalMapping) (bool, error) {
	if !v.Allocation().Valid() || mapping.Digest() == "" {
		return false, errFacilityFence
	}
	return r.reserveOrCommitFacilityWithSignedCandidate(ctx, p, false, &facilitySignedReservation{evidence: v, mapping: mapping})
}

// reserveSignedFacilityWithPermitCandidate consumes an independently issued
// permit in the existing verified reservation transaction. This remains an
// unmounted candidate: callers cannot supply an unverified assessment and
// the database independently enforces atomic claim and receipt insertion.
func (r *Repository) reserveSignedFacilityWithPermitCandidate(ctx context.Context, p facilityReserveRequest, v observation.VerifiedFacilityAssessment, mapping *facility.CanonicalMapping, permitID string) (bool, error) {
	return r.signedFacilityReservationPermitCandidate(ctx, p, v, mapping, permitID, false)
}

// recoverSignedFacilityReservationPermitCandidate only confirms an exact
// historical hold using its original evidence and consumed permit. A missing
// receipt returns false without attempting a new reservation. A true result
// is not current approval, timely-commit proof, promotion or release authority.
func (r *Repository) recoverSignedFacilityReservationPermitCandidate(ctx context.Context, p facilityReserveRequest, v observation.VerifiedFacilityAssessment, mapping *facility.CanonicalMapping, permitID string) (bool, error) {
	return r.signedFacilityReservationPermitCandidate(ctx, p, v, mapping, permitID, true)
}

func (r *Repository) signedFacilityReservationPermitCandidate(ctx context.Context, p facilityReserveRequest, v observation.VerifiedFacilityAssessment, mapping *facility.CanonicalMapping, permitID string, recoveryOnly bool) (bool, error) {
	if !validSHA256Digest(permitID) || !v.Allocation().Valid() || mapping.Digest() == "" {
		return false, errFacilityFence
	}
	return r.reserveOrCommitFacilityWithSignedCandidate(ctx, p, false, &facilitySignedReservation{evidence: v, mapping: mapping, permitID: permitID, recoveryOnly: recoveryOnly})
}

const facilityPermitClaimSQL = `SELECT public.compute_facility_claim_reservation_permit($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`
const facilityPermitReplaySQL = `SELECT public.compute_facility_replay_reservation_permit($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`
const facilityPermitCommittedCheckSQL = `SELECT public.compute_facility_check_committed_reservation_permit($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`

func facilityPermitArgs(p facilityReserveRequest, signed *facilitySignedReservation, requestDigest string) ([]any, error) {
	demandDigest, err := facilityReservationDemandSetDigest(p)
	if err != nil {
		return nil, err
	}
	return []any{signed.permitID, signed.evidence.Assessment().Power.FacilityID,
		p.AllocationID, p.WorkloadID, p.TenantID, p.ProviderID, p.Generation,
		signed.evidence.Allocation().CreateOperationID, requestDigest, signed.mapping.Digest(), demandDigest}, nil
}

// checkCommittedSignedFacilityReservationPermitCandidate confirms a durable
// claim while its database validation windows are still open. A true result
// is only an observation at that instant, never dispatch or signed promotion
// authority. Historical replay is intentionally a separate path.
func (r *Repository) checkCommittedSignedFacilityReservationPermitCandidate(ctx context.Context, p facilityReserveRequest, v observation.VerifiedFacilityAssessment, mapping *facility.CanonicalMapping, permitID string) (bool, error) {
	if !validSHA256Digest(permitID) {
		return false, errFacilityFence
	}
	signed := &facilitySignedReservation{evidence: v, mapping: mapping, permitID: permitID}
	digest, err := signedFacilityRequestDigest(signed)
	if err != nil {
		return false, err
	}
	args, err := facilityPermitArgs(p, signed, digest)
	if err != nil {
		return false, err
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	scope, err := lockFacilityAllocation(ctx, tx, p)
	if err != nil {
		return false, err
	}
	if !scope.current(p) || scope.phase != "PENDING" {
		return false, errFacilityFence
	}
	var current bool
	if err := tx.QueryRowContext(ctx, facilityPermitCommittedCheckSQL, args...).Scan(&current); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return current, nil
}

func (r *Repository) reserveOrCommitFacilityWithSignedCandidate(ctx context.Context, p facilityReserveRequest, commit bool, signed *facilitySignedReservation) (bool, error) {
	recoveryOnly := signed != nil && signed.recoveryOnly
	if (commit && signed != nil) || (recoveryOnly && !validSHA256Digest(signed.permitID)) {
		return false, errFacilityFence
	}
	requestDigest, err := signedFacilityRequestDigest(signed)
	if err != nil {
		return false, err
	}
	demands, err := canonicalFacilityDemands(p)
	if err != nil {
		return false, err
	}
	var permitArgs []any
	if signed != nil && signed.permitID != "" {
		permitArgs, err = facilityPermitArgs(p, signed, requestDigest)
		if err != nil {
			return false, err
		}
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	scope, err := lockFacilityAllocation(ctx, tx, p)
	if err != nil {
		return false, err
	}

	// Historical exact replay is non-actuating even if evidence has expired
	// or the Allocation has subsequently entered a different phase.
	existing, receipts, existingState, boundCreate, err := readFacilityReceipts(ctx, tx, p)
	if err != nil {
		return false, err
	}
	if len(existing) != 0 {
		if !slices.Equal(existing, demands) {
			return false, ErrIdempotencyConflict
		}
		// Never treat a legacy hold as a signed replay (or vice versa).
		// The signed commitment protocol is deliberately not implemented.
		var historicalApproval string
		for _, proof := range receipts {
			if proof.signedRequestDigest != requestDigest {
				return false, ErrIdempotencyConflict
			}
			if signed == nil {
				if proof.signedApproval != "" {
					return false, errFacilityFence
				}
				continue
			}
			var approval facilityStoredApproval
			if json.Unmarshal([]byte(proof.signedApproval), &approval) != nil || !approval.matches(signed) ||
				(historicalApproval != "" && historicalApproval != proof.signedApproval) {
				return false, errFacilityFence
			}
			historicalApproval = proof.signedApproval
		}
		if len(permitArgs) != 0 {
			var consumed bool
			if err := tx.QueryRowContext(ctx, facilityPermitReplaySQL, permitArgs...).Scan(&consumed); err != nil {
				return false, err
			}
			if !consumed {
				return false, ErrIdempotencyConflict
			}
		}
		if !commit || existingState == "COMMITTED" {
			if err := tx.Commit(); err != nil {
				return false, err
			}
			return recoveryOnly, nil
		}
	} else if commit {
		return false, errFacilityFence
	} else if recoveryOnly {
		// Do not enter the new reservation or claim path on recovery.
		return false, nil
	}
	if !scope.current(p) || scope.phase != "PENDING" {
		return false, errFacilityFence
	}

	// New reservations and commitments must precede dispatch. Exact historical
	// replays above remain non-actuating even after the Operation advances.
	create, err := lockFacilityAcceptedCreate(ctx, tx, p)
	if err != nil {
		return false, err
	}
	if create.Status != operation.Pending || create.Version != 1 || (commit && boundCreate != create.ID) {
		return false, errFacilityFence
	}

	var topology facilityTopologyReceipt
	var signedProof facilitySignedPlacementReceipt
	var storedApproval string
	if signed == nil {
		topology, err = lockFacilityTopology(ctx, tx, p, create.ID, demands)
	} else {
		signedProof, err = lockSignedFacilityPlacementReceiptCandidate(ctx, tx, p, signed.evidence, signed.mapping)
		topology = signedProof.topology
	}
	if err != nil {
		return false, err
	}
	if signed != nil {
		if err := lockFacilitySignerRegistryCandidate(ctx, tx, signedProof.pin.FacilityID, signed.evidence.SignerAttributions()); err != nil {
			return false, err
		}
		approval := signedProof.storedApproval(signed.evidence)
		if !approval.matches(signed) {
			return false, errFacilityFence
		}
		raw, err := json.Marshal(approval)
		if err != nil {
			return false, err
		}
		storedApproval = string(raw)
	}
	if len(permitArgs) != 0 {
		if _, err := tx.ExecContext(ctx, facilityPermitClaimSQL, permitArgs...); err != nil {
			return false, err
		}
	}
	// Revalidate the same receipt under the already acquired row locks.
	// This closure never grants authority outside this transaction.
	recheckSigned := func() error {
		if signed == nil {
			return nil
		}
		current, err := lockSignedFacilityPlacementReceiptCandidate(ctx, tx, p, signed.evidence, signed.mapping)
		if err != nil {
			return err
		}
		if !signedProof.same(current) {
			return errFacilityFence
		}
		return lockFacilitySignerRegistryCandidate(ctx, tx, signedProof.pin.FacilityID, signed.evidence.SignerAttributions())
	}
	locked := make([]facilityLockedDomain, len(demands))
	for i, d := range demands {
		l, err := lockFacilityDomain(ctx, tx, d)
		if errors.Is(err, sql.ErrNoRows) {
			return false, errFacilityFence
		}
		if err != nil {
			return false, err
		}
		if err := requireFacilityTelemetryCandidate(ctx, tx, &l); err != nil {
			return false, err
		}
		if (!commit && l.snapshot.Revision != d.Revision) || l.qualificationState != "QUALIFIED" ||
			l.qualificationEvidenceType != "REAL" || l.qualification.revision <= 0 ||
			!validSHA256Digest(l.qualification.digest) || l.qualification.validUntil.IsZero() {
			return false, errFacilityFence
		}
		if commit {
			proof := receipts[d.Domain]
			if !currentFacilityTelemetry(l, proof.telemetry, d.Revision, proof.digest, proof.validUntil) ||
				!l.qualification.same(proof.qualification) || !topology.same(proof.topology) {
				return false, errFacilityFence
			}
		}
		locked[i] = l
	}
	for i, d := range demands {
		l := &locked[i]
		if err := readFacilityDomainCharges(ctx, tx, d, &l.snapshot); err != nil {
			return false, err
		}
		budget, err := facility.EvaluateBudget(l.snapshot)
		// Unknown actual or an actual overage denies new commitments. For
		// promotion the requested watts are already charged as RESERVED:
		// requiring that much *additional* headroom would double-count.
		if err != nil || !budget.ActualKnown || budget.ActualOverageWatts != 0 ||
			budget.DeficitWatts != 0 || (!commit && budget.AvailableWatts < d.Watts) {
			return false, errFacilityCapacity
		}
	}
	if err := recheckSigned(); err != nil {
		return false, err
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return false, err
	}
	if !now.Before(topology.validUntil) {
		return false, errFacilityFence
	}
	for _, l := range locked {
		if !now.Before(l.validUntil) || !now.Before(l.qualification.validUntil) {
			return false, errFacilityFence
		}
	}
	if commit {
		for i, d := range demands {
			l := locked[i]
			result, err := tx.ExecContext(ctx, `UPDATE public.compute_facility_capacity_reservations
				SET state='COMMITTED',committed_at=clock_timestamp(),commit_domain_revision=$5,
				    commit_evidence_digest=$6,commit_evidence_valid_until=$7
				WHERE allocation_id=$1 AND tenant_id=$2 AND domain_id=$3 AND kind=$4 AND state='RESERVED'`,
				p.AllocationID, p.TenantID, d.Domain.ID, d.Domain.Kind, l.snapshot.Revision, l.digest, l.validUntil)
			if err != nil {
				return false, err
			}
			affected, err := result.RowsAffected()
			if err != nil {
				return false, err
			}
			if affected != 1 {
				return false, errFacilityFence
			}
		}
		if err := tx.Commit(); err != nil {
			return false, err
		}
		return true, nil
	}
	for i, d := range demands {
		l := locked[i]
		pin := l.telemetry.pin()
		if _, err := tx.ExecContext(ctx, `INSERT INTO public.compute_facility_capacity_reservations
			(allocation_id,workload_id,tenant_id,provider_id,desired_generation,create_operation_id,domain_id,kind,domain_revision,watts,evidence_digest,evidence_valid_until,
			qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until,qualification_watts,
			topology_revision,topology_evidence_digest,topology_valid_until,topology_manifest_digest,telemetry_mode,telemetry_source_id,telemetry_key_digest,signed_request_digest,signed_approval_receipt,reserved_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,'REAL',$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,NULLIF($24,''),NULLIF($25,'')::jsonb,clock_timestamp())`,
			p.AllocationID, p.WorkloadID, p.TenantID, p.ProviderID, p.Generation, create.ID, d.Domain.ID, d.Domain.Kind,
			d.Revision, d.Watts, l.digest, l.validUntil,
			l.qualification.revision, l.qualification.digest, l.qualification.validUntil, l.qualification.watts,
			topology.revision, topology.digest, topology.validUntil, topology.manifestDigest,
			pin.mode, pin.id, pin.keyDigest, requestDigest, storedApproval); err != nil {
			return false, err
		}
	}
	// Even if writing the rows consumed time, a stale signed declaration
	// or approval cannot leave a newly committed hold. Roll back all rows.
	if err := recheckSigned(); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// readFacilityDomainCharges reads live Operation state, so a lost ACK is
// conservative even before its audit observation is persisted. UNKNOWN is
// still charged exactly once, but cannot justify actual managed load.
func readFacilityDomainCharges(ctx context.Context, tx *sql.Tx, d facilityDemand, snapshot *facility.BudgetSnapshot) error {
	return tx.QueryRowContext(ctx, `SELECT
		COALESCE(sum(watts) FILTER (WHERE accounting_state IN ('RESERVED','UNKNOWN')),0)::bigint,
		COALESCE(sum(watts) FILTER (WHERE accounting_state='COMMITTED'),0)::bigint
		FROM public.compute_facility_capacity_accounting WHERE domain_id=$1 AND kind=$2`,
		d.Domain.ID, d.Domain.Kind).Scan(&snapshot.ReservedWatts, &snapshot.CommittedWatts)
}

// observeFacilityCandidate records an audit projection of the exact accepted
// CREATE and the existing budget receipt. It changes neither authority. A
// version mismatch rejects delayed events; UNKNOWN/terminal failure never
// removes an underlying reservation, regardless of physical evidence expiry.
func (r *Repository) observeFacilityCandidate(ctx context.Context, p facilityReserveRequest, expectedVersion uint64) (bool, error) {
	demands, err := canonicalFacilityDemands(p)
	if err != nil || expectedVersion == 0 {
		return false, errFacilityFence
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := lockFacilityAllocation(ctx, tx, p); err != nil {
		return false, err
	}
	existing, _, receiptState, boundCreate, err := readFacilityReceipts(ctx, tx, p)
	if err != nil {
		return false, err
	}
	if !slices.Equal(existing, demands) {
		return false, errFacilityFence
	}
	o, err := lockFacilityAcceptedCreate(ctx, tx, p)
	if err != nil {
		return false, err
	}
	if o.Version != expectedVersion || o.ID != boundCreate {
		return false, errFacilityFence
	}
	// All rows have the same immutable binding and base reservation phase.
	var state string
	if err := tx.QueryRowContext(ctx, `SELECT DISTINCT accounting_state
		FROM public.compute_facility_capacity_accounting WHERE allocation_id=$1`,
		p.AllocationID).Scan(&state); err != nil {
		return false, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO public.compute_facility_capacity_observations
		(allocation_id,workload_id,tenant_id,provider_id,desired_generation,create_operation_id,operation_version,fence_token,operation_status,reservation_state,accounting_state)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT DO NOTHING`,
		p.AllocationID, p.WorkloadID, p.TenantID, p.ProviderID, p.Generation, o.ID, int64(o.Version), int64(o.FenceToken), o.Status, receiptState, state)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return affected == 1, nil
}

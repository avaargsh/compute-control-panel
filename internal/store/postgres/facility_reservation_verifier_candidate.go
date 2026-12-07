package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/observation"
)

// Candidate trusted-process inputs: topology and policies must come from
// independently administered configuration, never a tenant-selected policy.
// The raw claims/signatures are reverified in this process, not accepted as
// a caller's already-verified boolean or digest.
type facilityPermitEvidenceCandidate struct {
	topology      *observation.FacilityTopology
	power         observation.SignedPowerEvidence
	powerPolicy   observation.PowerEvidencePolicy
	cooling       observation.SignedCoolingEvidence
	coolingPolicy observation.ThermalEvidencePolicy
}

func (e facilityPermitEvidenceCandidate) verify(now time.Time) (observation.VerifiedFacilityAssessment, error) {
	return e.topology.AssessSignedFacilityBudget(now, e.power, e.powerPolicy, e.cooling, e.coolingPolicy)
}

type facilityIssuedPermitCandidate struct {
	id         string
	validUntil time.Time
}

// issueFacilityReservationPermitCandidate issues an attestation, not a hold.
// It must execute on a separate restricted verifier LOGIN. No ledger writes,
// capacity claim, lifecycle or public endpoint are provided by this path.
// The database still trusts the verifier credentials to insert attestations:
// arbitrary raw INSERT by a compromised verifier is not cryptographically
// prevented by this Go helper.
func issueFacilityReservationPermitCandidate(ctx context.Context, db *sql.DB, p facilityReserveRequest, mapping *facility.CanonicalMapping, evidence facilityPermitEvidenceCandidate) (facilityIssuedPermitCandidate, error) {
	return issueFacilityReservationPermitWithLifetimeCandidate(ctx, db, p, mapping, evidence, time.Minute)
}

// A trusted service may shorten, but never extend, the candidate's issuance
// window. Every independently derived evidence deadline still takes priority.
func issueFacilityReservationPermitWithLifetimeCandidate(ctx context.Context, db *sql.DB, p facilityReserveRequest, mapping *facility.CanonicalMapping, evidence facilityPermitEvidenceCandidate, lifetime time.Duration) (facilityIssuedPermitCandidate, error) {
	deny := func(err error) (facilityIssuedPermitCandidate, error) {
		return facilityIssuedPermitCandidate{}, err
	}
	if ctx == nil || db == nil || mapping.Digest() == "" || lifetime <= 0 || lifetime > time.Minute {
		return deny(errFacilityFence)
	}
	demands, err := canonicalFacilityDemands(p)
	if err != nil {
		return deny(err)
	}
	demandDigest, err := facilityReservationDemandSetDigest(p)
	if err != nil {
		return deny(err)
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return deny(err)
	}
	defer tx.Rollback()
	var restricted bool
	if err := tx.QueryRowContext(ctx, `SELECT session_user=current_user
		AND current_user<>'ccp_facility_verifier_candidate'
		AND pg_has_role(current_user,'ccp_facility_verifier_candidate','USAGE')
		AND NOT pg_has_role(current_user,'ccp_facility_writer_candidate','MEMBER')
		AND NOT (SELECT rolsuper OR rolcreaterole OR rolcreatedb OR rolbypassrls OR rolreplication
			FROM pg_catalog.pg_roles WHERE rolname=current_user)`).Scan(&restricted); err != nil {
		return deny(err)
	}
	if !restricted {
		return deny(errFacilityFence)
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
		return deny(err)
	}
	verified, err := evidence.verify(now)
	if err != nil || verified.Assessment().Outcome != observation.FacilityBudgetWithinDeclared {
		return deny(errFacilityFence)
	}
	proof, err := lockSignedFacilityPlacementReceiptCandidate(ctx, tx, p, verified, mapping)
	if err != nil {
		return deny(err)
	}
	registryUntil, err := lockFacilitySignerRegistryDeadlineCandidate(ctx, tx, proof.pin.FacilityID, verified.SignerAttributions())
	if err != nil {
		return deny(err)
	}
	expires := verified.Assessment().ExpiresAt
	for _, deadline := range []time.Time{proof.approval.validUntil, proof.topology.validUntil, registryUntil} {
		if deadline.Before(expires) {
			expires = deadline
		}
	}
	locked := make([]facilityLockedDomain, len(demands))
	for i, d := range demands {
		l, err := lockFacilityDomain(ctx, tx, d)
		if errors.Is(err, sql.ErrNoRows) {
			return deny(errFacilityFence)
		}
		if err != nil {
			return deny(err)
		}
		if err := requireFacilityTelemetryCandidate(ctx, tx, &l); err != nil {
			return deny(err)
		}
		if l.snapshot.Revision != d.Revision || l.qualificationState != "QUALIFIED" ||
			l.qualificationEvidenceType != "REAL" || l.qualification.revision <= 0 ||
			!validSHA256Digest(l.qualification.digest) || !validSHA256Digest(l.digest) ||
			l.qualification.watts < d.Watts {
			return deny(errFacilityFence)
		}
		locked[i] = l
		for _, deadline := range []time.Time{l.validUntil, l.qualification.validUntil} {
			if deadline.Before(expires) {
				expires = deadline
			}
		}
	}
	// Any lock wait may have crossed an authority or evidence deadline.
	current, err := lockSignedFacilityPlacementReceiptCandidate(ctx, tx, p, verified, mapping)
	if err != nil {
		return deny(err)
	}
	if !proof.same(current) {
		return deny(errFacilityFence)
	}
	if _, err := lockFacilitySignerRegistryDeadlineCandidate(ctx, tx, proof.pin.FacilityID, verified.SignerAttributions()); err != nil {
		return deny(err)
	}
	if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
		return deny(err)
	}
	if capped := now.Add(lifetime); capped.Before(expires) {
		expires = capped
	}
	if !verified.FreshAt(now) || !now.Before(expires) {
		return deny(errFacilityFence)
	}
	requestDigest, err := signedFacilityRequestDigest(&facilitySignedReservation{evidence: verified, mapping: mapping})
	if err != nil {
		return deny(err)
	}
	binding := verified.Allocation()
	plan, err := facilityReservationReceiptPlanCandidate(p, binding, demands, locked, proof.topology, proof.storedApproval(verified))
	if err != nil {
		return deny(err)
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return deny(err)
	}
	permit := facilityIssuedPermitCandidate{id: telemetryDigest(nonce[:]), validUntil: expires}
	if result, err := tx.ExecContext(ctx, `INSERT INTO public.compute_facility_reservation_permits
		(permit_id,facility_id,allocation_id,workload_id,tenant_id,provider_id,desired_generation,
		 create_operation_id,signed_request_digest,mapping_digest,demand_set_digest,valid_until,
		 project_id,pool_id,workload_version,allocation_version,workload_request_digest,create_request_digest,receipt_plan)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19::jsonb)`,
		permit.id, proof.pin.FacilityID, p.AllocationID, p.WorkloadID, p.TenantID, p.ProviderID, p.Generation,
		binding.CreateOperationID, requestDigest, mapping.Digest(), demandDigest, permit.validUntil,
		binding.Scope.ProjectID, binding.Scope.PoolID, binding.WorkloadVersion, binding.AllocationVersion,
		binding.WorkloadRequestDigest, binding.CreateRequestDigest, plan); err != nil {
		return deny(err)
	} else if n, err := result.RowsAffected(); err != nil || n != 1 {
		if err != nil {
			return deny(err)
		}
		return deny(errFacilityFence)
	}
	if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
		return deny(err)
	}
	if !now.Before(expires) {
		return deny(errFacilityFence)
	}
	if err := tx.Commit(); err != nil {
		return deny(err)
	}
	return permit, nil
}

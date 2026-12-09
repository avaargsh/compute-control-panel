package postgres

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// These typed, ordered fields are an audit snapshot of the exact transaction,
// not a permit or a second Allocation. Include the actual global ledger sums
// so even an otherwise-valid change in held demand requires fresh evidence.
type facilityAdmissionDecisionDomain struct {
	Demand                facilityDemand
	Snapshot              facility.BudgetSnapshot
	TelemetryMode         string
	TelemetrySourceID     string
	TelemetryKeyDigest    string
	TelemetryDigest       string
	TelemetryValidUntil   time.Time
	ReserveDigest         string
	ReserveValidUntil     time.Time
	CommitRevision        int64
	CommitDigest          string
	CommitValidUntil      time.Time
	QualificationRevision int64
	QualificationDigest   string
	QualificationWatts    int64
	QualificationUntil    time.Time
}

type facilityAdmissionDecisionBasis struct {
	Version                string
	Request                facilityReserveRequest
	WorkloadVersion        int64
	AllocationVersion      int64
	CreateVersion          uint64
	ObservedGeneration     int64
	WorkloadPhase          string
	SourceKeyDigest        string
	TopologyRevision       int64
	TopologyDigest         string
	TopologyManifestDigest string
	TopologyValidUntil     time.Time
	ValidUntil             time.Time
	Domains                []facilityAdmissionDecisionDomain
}

func buildFacilityAdmissionDecisionBasis(p facilityReserveRequest, scope facilityAllocationScope, create operation.Operation, policy provider.FacilityAdmissionSourcePolicy, o provider.FacilityAdmissionObservation, topology facilityTopologyReceipt, demands []facilityDemand, receipts map[facility.Domain]facilityReceipt, locked []facilityLockedDomain, now time.Time) (facilityAdmissionDecisionBasis, error) {
	// PostgreSQL timestamps have microsecond precision; truncate the
	// deadline down, never extend freshness by rounding up.
	deadline := o.ObservedAt.Add(policy.MaximumAge).UTC()
	for _, until := range []time.Time{policy.ValidUntil, topology.validUntil} {
		if until.Before(deadline) {
			deadline = until.UTC()
		}
	}
	p.Demands = demands
	b := facilityAdmissionDecisionBasis{
		Version: "ccp.facility.admission-basis.v1", Request: p,
		WorkloadVersion: scope.workloadVersion, AllocationVersion: scope.allocationVersion,
		CreateVersion: create.Version, ObservedGeneration: scope.observedGeneration, WorkloadPhase: scope.workloadPhase,
		SourceKeyDigest: telemetryDigest(policy.PublicKey), TopologyRevision: topology.revision,
		TopologyDigest: topology.digest, TopologyManifestDigest: topology.manifestDigest, TopologyValidUntil: topology.validUntil.UTC(),
		Domains: make([]facilityAdmissionDecisionDomain, len(demands)),
	}
	for i, d := range demands {
		l, proof := locked[i], receipts[d.Domain]
		pin := l.telemetry.pin()
		b.Domains[i] = facilityAdmissionDecisionDomain{
			Demand: d, Snapshot: l.snapshot, TelemetryMode: pin.mode, TelemetrySourceID: pin.id, TelemetryKeyDigest: pin.keyDigest,
			TelemetryDigest: l.digest, TelemetryValidUntil: l.validUntil.UTC(),
			ReserveDigest: proof.digest, ReserveValidUntil: proof.validUntil.UTC(),
			CommitRevision: proof.commitRevision, CommitDigest: proof.commitDigest, CommitValidUntil: proof.commitValidUntil.UTC(),
			QualificationRevision: l.qualification.revision, QualificationDigest: l.qualification.digest,
			QualificationWatts: l.qualification.watts, QualificationUntil: l.qualification.validUntil.UTC(),
		}
		for _, until := range []time.Time{l.validUntil, l.qualification.validUntil} {
			if until.Before(deadline) {
				deadline = until.UTC()
			}
		}
	}
	b.ValidUntil = deadline.Truncate(time.Microsecond)
	if !now.Before(b.ValidUntil) {
		return facilityAdmissionDecisionBasis{}, errFacilityFence
	}
	return b, nil
}

// The exact signed assertion identifies at most one historical candidate.
// A new live capacity basis MUST use a newly signed observation, rather than
// silently rewriting the receipt or minting another candidate from the same
// old Kubernetes snapshot. Exact replay is still re-evaluated under locks.
func (r *Repository) recordFacilityAdmissionDecisionCandidate(ctx context.Context, p facilityReserveRequest, signed provider.SignedFacilityAdmissionObservation) (string, bool, error) {
	return r.facilityAdmissionDecisionCandidate(ctx, p, signed, "", true)
}

// Recheck never inserts a missing decision and never returns an execution
// permit. Future controllers must implement their own UID/RV guarded write,
// uncertain-result reconciliation and cross-system revocation policy.
func (r *Repository) recheckFacilityAdmissionDecisionCandidate(ctx context.Context, p facilityReserveRequest, signed provider.SignedFacilityAdmissionObservation, decisionID string) error {
	if !validSHA256Digest(decisionID) {
		return errFacilityFence
	}
	_, _, err := r.facilityAdmissionDecisionCandidate(ctx, p, signed, decisionID, false)
	return err
}

func (r *Repository) facilityAdmissionDecisionCandidate(ctx context.Context, p facilityReserveRequest, signed provider.SignedFacilityAdmissionObservation, expectedID string, record bool) (string, bool, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	basis, err := checkFacilityAdmissionCandidateTx(ctx, tx, p, signed)
	if err != nil {
		return "", false, err
	}
	payload := provider.FacilityAdmissionSigningBytes(signed.Observation)
	// Fixed-length Ed25519 signature follows a domain-separated payload.
	decisionID := telemetryDigest(append(bytes.Clone(payload), signed.Signature...))
	if expectedID != "" && decisionID != expectedID {
		return "", false, errFacilityFence
	}
	basisPayload, err := json.Marshal(basis)
	if err != nil {
		return "", false, err
	}
	basisDigest := telemetryDigest(basisPayload)
	if len(payload) > 2<<20 || len(basisPayload) > 1<<20 {
		return "", false, errFacilityFence
	}
	// Allocation lock serializes duplicate inserts, including from separate
	// connections. The immutable row is looked up only after live checks.
	o, e := signed.Observation, signed.Observation.Evidence
	var oldPayload, oldSignature, oldBasis []byte
	var oldDigest string
	var oldUntil time.Time
	err = tx.QueryRowContext(ctx, `SELECT observation_payload,signature,basis_payload,basis_digest,valid_until
		FROM public.compute_facility_admission_decisions
		WHERE decision_id=$1 AND tenant_id=$2 AND workload_id=$3 AND allocation_id=$4 AND provider_id=$5
		AND desired_generation=$6 AND create_operation_id=$7 AND cluster_scope=$8 AND namespace=$9
		AND source_id=$10 AND key_id=$11 AND check_name=$12 AND cluster_queue=$13
		AND job_uid=$14 AND job_resource_version=$15 AND kueue_workload_uid=$16 AND kueue_workload_resource_version=$17
		AND observed_at=$18`,
		decisionID, p.TenantID, p.WorkloadID, p.AllocationID, p.ProviderID, p.Generation, o.CreateOperationID,
		o.ClusterScope, e.Job.Namespace, o.SourceID, o.KeyID, o.CheckName, o.ClusterQueue, e.Job.UID, e.Job.ResourceVersion,
		e.KueueWorkload.UID, e.KueueWorkload.ResourceVersion, o.ObservedAt.UTC().Truncate(time.Microsecond)).Scan(&oldPayload, &oldSignature, &oldBasis, &oldDigest, &oldUntil)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", false, err
	}
	created := errors.Is(err, sql.ErrNoRows)
	if created && !record {
		return "", false, errFacilityFence
	}
	if !created && (!bytes.Equal(oldPayload, payload) || !bytes.Equal(oldSignature, signed.Signature) ||
		!bytes.Equal(oldBasis, basisPayload) || oldDigest != basisDigest || !oldUntil.Equal(basis.ValidUntil)) {
		return "", false, errFacilityFence
	}
	// Recheck the common deadline after serializing the evidence and reading
	// the journal. No success if enough time was consumed while doing so.
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return "", false, err
	}
	if !now.Before(basis.ValidUntil) {
		return "", false, errFacilityFence
	}
	if created {
		_, err = tx.ExecContext(ctx, `INSERT INTO public.compute_facility_admission_decisions
			(decision_id,tenant_id,workload_id,allocation_id,provider_id,desired_generation,create_operation_id,
			cluster_scope,namespace,source_id,key_id,check_name,cluster_queue,job_uid,job_resource_version,
			kueue_workload_uid,kueue_workload_resource_version,observed_at,recorded_at,valid_until,observation_payload,signature,basis_payload,basis_digest)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24)`,
			decisionID, p.TenantID, p.WorkloadID, p.AllocationID, p.ProviderID, p.Generation, o.CreateOperationID,
			o.ClusterScope, e.Job.Namespace, o.SourceID, o.KeyID, o.CheckName, o.ClusterQueue, e.Job.UID, e.Job.ResourceVersion,
			e.KueueWorkload.UID, e.KueueWorkload.ResourceVersion, o.ObservedAt.UTC().Truncate(time.Microsecond), now,
			basis.ValidUntil, payload, signed.Signature, basisPayload, basisDigest)
		if err != nil {
			return "", false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", false, err
	}
	return decisionID, created, nil
}

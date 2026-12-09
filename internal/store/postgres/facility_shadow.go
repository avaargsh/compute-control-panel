package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/avaargsh/compute-control-panel/internal/observation"
)

// ReserveFacilityShadowCandidate extends the existing thermal shadow hold
// with independently signed power evidence and charges. Both dimensions
// are checked and written under the same facility lock and transaction;
// they share the Allocation/CREATE fence and earliest evidence expiry.
// Like the thermal-only experiment, this has no production dispatch or
// admission authority. The caller independently authorizes current policy,
// topology, facility identity and Project scope. No rotation/release API.
func (r *Repository) ReserveFacilityShadowCandidate(ctx context.Context, v observation.VerifiedFacilityAssessment) (bool, error) {
	if r == nil || r.db == nil || ctx == nil || ctx.Err() != nil {
		return false, ErrThermalShadowUnproven
	}
	j, err := prepareJointShadow(v)
	if err != nil {
		return false, err
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	created, err := reserveFacilityShadowTx(ctx, tx, v.CoolingEvidence(), j)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return created, nil
}

type jointShadow struct {
	receipt    observation.VerifiedFacilityAssessment
	assessment observation.FacilityBudgetAssessment
	digests    observation.FacilityEvidenceDigests
	evidence   observation.SignedPowerPayloads
	hostJSON   []byte
}

// Only the immutable verified receipt can construct this extension. Capture
// its cloned accessors once; never accept caller-built assessment/charges.
func prepareJointShadow(v observation.VerifiedFacilityAssessment) (*jointShadow, error) {
	a, d, e := v.Assessment(), v.Digests(), v.PowerEvidence()
	cb, cd := v.CoolingEvidence().Digests()
	if !v.Allocation().Valid() || a.Admitted || a.Power.Admitted || a.Cooling.Admitted ||
		(a.Outcome != observation.FacilityBudgetWithinDeclared && a.Outcome != observation.FacilityBudgetExceeded) ||
		a.Power.FacilityID != a.Cooling.FacilityID || a.Power.TopologyRevision != a.Cooling.TopologyRevision ||
		len(a.Power.Constraints) == 0 || len(a.Power.HostCharges) == 0 ||
		d.TopologySHA256 == "" || d.PowerBudgetSHA256 == "" || d.PowerDemandSHA256 == "" ||
		cb == "" || cd == "" || cb != d.CoolingBudgetSHA256 || cd != d.CoolingDemandSHA256 ||
		len(e.BudgetPayload) == 0 || len(e.DemandPayload) == 0 || len(e.BudgetSignature) != 64 || len(e.DemandSignature) != 64 {
		return nil, ErrThermalShadowUnproven
	}
	hostJSON, err := json.Marshal(a.Power.HostCharges)
	if err != nil {
		return nil, ErrThermalShadowUnproven
	}
	return &jointShadow{receipt: v, assessment: a, digests: d, evidence: e, hostJSON: hostJSON}, nil
}

// Exact replay must retain both original evidence sets and every normalized
// power charge, not merely the thermal demand or a matching total.
func (j *jointShadow) checkReplay(ctx context.Context, tx *sql.Tx, allocation, facility string) error {
	var exact bool
	e, d := j.evidence, j.digests
	err := tx.QueryRowContext(ctx, `SELECT
		topology_sha256=$3 AND power_budget_revision=$4 AND power_budget_sha256=$5 AND power_demand_sha256=$6
		AND power_budget_payload=$7 AND power_budget_signature=$8 AND power_demand_payload=$9 AND power_demand_signature=$10
		AND power_host_charges=$11::jsonb
		FROM ccp_thermal_shadow_candidate.joint_evidence WHERE allocation_id=$1 AND facility_id=$2`,
		allocation, facility, d.TopologySHA256, j.assessment.Power.BudgetRevision, d.PowerBudgetSHA256, d.PowerDemandSHA256,
		e.BudgetPayload, e.BudgetSignature, e.DemandPayload, e.DemandSignature, j.hostJSON).Scan(&exact)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrThermalShadowUnproven
	}
	if err != nil {
		return err
	}
	if !exact {
		return ErrIdempotencyConflict
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM ccp_thermal_shadow_candidate.power_charges WHERE allocation_id=$1`, allocation).Scan(&count); err != nil || count != len(j.assessment.Power.Constraints) {
		return ErrThermalShadowUnproven
	}
	for _, c := range j.assessment.Power.Constraints {
		var watts int64
		if err := tx.QueryRowContext(ctx, `SELECT watts FROM ccp_thermal_shadow_candidate.power_charges
			WHERE allocation_id=$1 AND facility_id=$2 AND scope_kind=$3 AND scope_id=$4`,
			allocation, facility, c.Scope.Kind, c.Scope.ID).Scan(&watts); err != nil || watts != c.DemandWatts {
			return ErrThermalShadowUnproven
		}
	}
	return nil
}

func (j *jointShadow) checkCapacity(ctx context.Context, tx *sql.Tx, facility string) error {
	for _, c := range j.assessment.Power.Constraints {
		if !c.Fits || c.DemandWatts <= 0 || c.DemandWatts > c.RemainingWatts {
			return ErrThermalShadowUnproven
		}
		var fits bool
		// SUM(bigint) is numeric. Include every hold regardless of expiry.
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(sum(watts),0) <= $4::bigint
			FROM ccp_thermal_shadow_candidate.power_charges WHERE facility_id=$1 AND scope_kind=$2 AND scope_id=$3`,
			facility, c.Scope.Kind, c.Scope.ID, c.RemainingWatts-c.DemandWatts).Scan(&fits); err != nil {
			return err
		}
		if !fits {
			return ErrThermalShadowExceeded
		}
	}
	return nil
}

func (j *jointShadow) insert(ctx context.Context, tx *sql.Tx, allocation, facility string) error {
	e, d := j.evidence, j.digests
	if _, err := tx.ExecContext(ctx, `INSERT INTO ccp_thermal_shadow_candidate.joint_evidence
		(allocation_id,facility_id,topology_sha256,power_budget_revision,power_budget_sha256,power_demand_sha256,
		 power_budget_payload,power_budget_signature,power_demand_payload,power_demand_signature,power_host_charges)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11::jsonb)`,
		allocation, facility, d.TopologySHA256, j.assessment.Power.BudgetRevision, d.PowerBudgetSHA256, d.PowerDemandSHA256,
		e.BudgetPayload, e.BudgetSignature, e.DemandPayload, e.DemandSignature, j.hostJSON); err != nil {
		return err
	}
	for _, c := range j.assessment.Power.Constraints {
		if _, err := tx.ExecContext(ctx, `INSERT INTO ccp_thermal_shadow_candidate.power_charges
			(allocation_id,facility_id,scope_kind,scope_id,watts) VALUES($1,$2,$3,$4,$5)`,
			allocation, facility, c.Scope.Kind, c.Scope.ID, c.DemandWatts); err != nil {
			return err
		}
	}
	return nil
}

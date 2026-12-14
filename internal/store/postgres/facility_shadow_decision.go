package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/observation"
)

type FacilityShadowVerdict string
type FacilityShadowReason string

const (
	FacilityShadowUnknown FacilityShadowVerdict = "UNKNOWN"
	FacilityShadowPass    FacilityShadowVerdict = "PASS"
	FacilityShadowDeny    FacilityShadowVerdict = "DENY"

	FacilityShadowEvidenceUnproven FacilityShadowReason = "EVIDENCE_UNPROVEN"
	FacilityShadowEvidenceConflict FacilityShadowReason = "EVIDENCE_CONFLICT"
	FacilityShadowStorageFailure   FacilityShadowReason = "STORAGE_FAILURE"
	FacilityShadowFits             FacilityShadowReason = "DECLARATION_AND_LEDGER_FIT"
	FacilityShadowExactHold        FacilityShadowReason = "EXACT_EXISTING_HOLD"
	FacilityShadowDeclaredPower    FacilityShadowReason = "DECLARED_POWER_EXCEEDED"
	FacilityShadowDeclaredCooling  FacilityShadowReason = "DECLARED_COOLING_EXCEEDED"
	FacilityShadowDeclaredBoth     FacilityShadowReason = "DECLARED_POWER_AND_COOLING_EXCEEDED"
	FacilityShadowHeldPower        FacilityShadowReason = "HELD_POWER_EXCEEDED"
	FacilityShadowHeldCooling      FacilityShadowReason = "HELD_COOLING_EXCEEDED"
)

// FacilityShadowDecision describes one advisory pre-CREATE evaluation at the
// locked ledger snapshot. PASS never commits capacity or permits dispatch.
// DENY identifies a decisive constraint, not an exhaustive bottleneck report.
// UNKNOWN carries no binding, digests, or timestamps. No shared balances or
// cross-tenant details are exposed. This is not a Kueue admission decision.
type FacilityShadowDecision struct {
	Verdict                        FacilityShadowVerdict
	Reason                         FacilityShadowReason
	Binding                        observation.ThermalAllocationBinding
	Digests                        observation.FacilityEvidenceDigests
	FacilityID                     string
	EvaluatedAt, EvidenceExpiresAt time.Time
}

// EvaluateFacilityShadowCandidate reuses the exact pre-CREATE reservation
// checks and physical facility mutex, but stops before any ledger INSERT.
// It rolls back the transaction to release row locks. A PASS is immediately
// subject to races with later writers and lifecycle changes; a new reservation
// must recheck everything. The caller must separately authorize scope, signer
// policy, facility and topology, exactly as on ReserveFacilityShadowCandidate.
// The receipt is not a proof of current key trust or hardware readiness.
func (r *Repository) EvaluateFacilityShadowCandidate(ctx context.Context, v observation.VerifiedFacilityAssessment) (FacilityShadowDecision, error) {
	unknown := func(err error) (FacilityShadowDecision, error) {
		reason := FacilityShadowStorageFailure
		switch {
		case errors.Is(err, ErrThermalShadowUnproven):
			reason = FacilityShadowEvidenceUnproven
		case errors.Is(err, ErrIdempotencyConflict):
			reason = FacilityShadowEvidenceConflict
		}
		return FacilityShadowDecision{Verdict: FacilityShadowUnknown, Reason: reason}, err
	}
	if r == nil || r.db == nil || ctx == nil || ctx.Err() != nil {
		return unknown(ErrThermalShadowUnproven)
	}
	j, err := prepareJointShadow(v)
	if err != nil {
		return unknown(err)
	}
	// FOR UPDATE/SHARE needs an ordinary transaction, not SQL READ ONLY.
	// The shared code returns before its first DML statement on a preview.
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return unknown(err)
	}
	defer tx.Rollback()
	var preview facilityShadowEvaluation
	_, err = evaluateOrReserveFacilityShadowTx(ctx, tx, v.CoolingEvidence(), j, &preview)
	if err != nil && !errors.Is(err, ErrThermalShadowExceeded) {
		return unknown(err)
	}
	// A budget denial must include a freshly evaluated decisive reason.
	if preview.reason == "" || preview.at.IsZero() {
		return unknown(ErrThermalShadowUnproven)
	}
	if rollbackErr := tx.Rollback(); rollbackErr != nil {
		return unknown(rollbackErr)
	}
	if err := ctx.Err(); err != nil {
		return unknown(err)
	}
	verdict := FacilityShadowPass
	if errors.Is(err, ErrThermalShadowExceeded) {
		verdict = FacilityShadowDeny
	}
	return FacilityShadowDecision{Verdict: verdict, Reason: preview.reason, Binding: v.Allocation(), Digests: j.digests,
		FacilityID: j.assessment.Power.FacilityID, EvaluatedAt: preview.at, EvidenceExpiresAt: preview.expires}, nil
}

type facilityShadowEvaluation struct {
	reason      FacilityShadowReason
	at, expires time.Time
}

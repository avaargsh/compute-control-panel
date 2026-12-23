package postgres

import (
	"context"
	"database/sql"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/identity"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// QuotaRouteCandidateObservation records local read-only policy and API
// structure. It cannot authorize a Job, certify readiness or reserve quota.
// The two systems do not share a transaction.
type QuotaRouteCandidateObservation struct {
	Policy QuotaBindingSnapshot
	Route  provider.KueueQueueRouteObservation
}

// ObserveQuotaRouteCandidate joins the current DB policy to an independently
// configured v1beta2 reader. The only route pin comes from DB authority.
// Re-read policy after the network round: fail closed on revocation, expiry,
// revision or pin drift. This is unmounted and not an effect-time fence.
func ObserveQuotaRouteCandidate(ctx context.Context, db *sql.DB, principal identity.WorkloadPrincipal, scope QuotaBindingScope, reader *provider.KueueV1Beta2QueueCandidate) (QuotaRouteCandidateObservation, error) {
	if reader == nil {
		return QuotaRouteCandidateObservation{}, ErrQuotaBindingUnavailable
	}
	return observeQuotaRouteCandidate(ctx, db, principal, scope, reader.ReadRouteCandidate)
}

func observeQuotaRouteCandidate(ctx context.Context, db *sql.DB, principal identity.WorkloadPrincipal, scope QuotaBindingScope,
	read func(context.Context, provider.KueueQueueRoutePin) (provider.KueueQueueRouteObservation, error)) (QuotaRouteCandidateObservation, error) {
	deny := func() (QuotaRouteCandidateObservation, error) {
		return QuotaRouteCandidateObservation{}, ErrQuotaBindingUnavailable
	}
	if ctx == nil || read == nil {
		return deny()
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	before, err := ReadQuotaBindingCandidate(ctx, db, principal, scope)
	if err != nil {
		return deny()
	}
	route, err := read(ctx, before.Pin)
	if err != nil {
		return deny()
	}
	after, err := ReadQuotaBindingCandidate(ctx, db, principal, scope)
	if err != nil || after.ObservedAt.Before(before.ObservedAt) || ctx.Err() != nil {
		return deny()
	}
	// Timestamp is the only expected difference. Preserve expiry, revision,
	// scope, endpoint anchor and all object identities in the comparison.
	before.ObservedAt = after.ObservedAt
	if before != after {
		return deny()
	}
	return QuotaRouteCandidateObservation{Policy: after, Route: route}, nil
}

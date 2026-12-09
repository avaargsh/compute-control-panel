package provider

import "context"

// ResolveDRAHistoricalCandidate is an unmounted, structural composition
// boundary. The caller must already have authenticated the signed envelope,
// tenant and registered Provider. The loader must independently obtain the
// operation, Allocation and observation records from trusted sources; receipt
// fields must never be used to synthesize those records. The restricted
// journal must still reverify signature, source trust and current DB state.
func ResolveDRAHistoricalCandidate(
	ctx context.Context,
	tenantID, providerID string,
	event DRAUnprepareEvent,
	lookup func(context.Context, string, string, DRAUnprepareEvent) (KueuePreDeleteDRASnapshot, bool, error),
	load func(context.Context, KueuePreDeleteDRASnapshot) (ReleaseEvidenceCandidate, error),
) (ReleaseEvidenceCandidate, error) {
	var zero ReleaseEvidenceCandidate
	if ctx == nil || lookup == nil || load == nil ||
		!validDRAReceiptSnapshotLookup(tenantID, providerID, event) || event.CompletedAt.IsZero() {
		return zero, ErrUncorrelatedDRAUnprepare
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	snapshot, found, err := lookup(ctx, tenantID, providerID, event)
	if err != nil {
		return zero, err
	}
	if !found || !preDeleteSnapshotMatchesDRAReceipt(snapshot, tenantID, providerID, event) ||
		event.CompletedAt.Before(snapshot.ObservedAt) {
		return zero, ErrUncorrelatedDRAUnprepare
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	// Keep the authoritative lookup result separate from loader-owned slices.
	snapshot = cloneKueuePreDeleteDRASnapshot(snapshot)
	candidate, err := load(ctx, cloneKueuePreDeleteDRASnapshot(snapshot))
	if err != nil {
		return zero, err
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if _, err := CorrelateReleaseEvidence(candidate); err != nil ||
		!preDeleteSnapshotMatchesReleaseCandidate(snapshot, candidate) ||
		candidate.PriorPodClaim.Claim.Device != event.AllocatedDevice ||
		event.Driver != event.AllocatedDevice.Driver {
		return zero, ErrUncorrelatedDRAUnprepare
	}
	candidate.PreDeleteSnapshot = &snapshot
	return candidate, nil
}

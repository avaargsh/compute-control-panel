package provider

import "context"

// ObserveBoundKubernetesReleaseEvidence adds current read-only Kubernetes
// observations to a candidate assembled from independent trusted history.
// The caller must authenticate the historical queue/Pod/Claim records and
// Kubernetes transport. Never reconstruct missing historical admission or
// queue identities from a receipt, a current queue or the pre-delete digest.
// This structural join is not a release authorization or driver attestation.
func (r *KubernetesObservationReader) ObserveBoundKubernetesReleaseEvidence(ctx context.Context, c ReleaseEvidenceCandidate) (ReleaseEvidenceCandidate, error) {
	reject := func() (ReleaseEvidenceCandidate, error) {
		return ReleaseEvidenceCandidate{}, ErrUncorrelatedReleaseEvidence
	}
	if ctx == nil || r == nil || c.PreDeleteSnapshot == nil {
		return reject()
	}
	if err := ctx.Err(); err != nil {
		return ReleaseEvidenceCandidate{}, err
	}
	pin := cloneKueuePreDeleteDRASnapshot(*c.PreDeleteSnapshot)
	c.PreDeleteSnapshot = &pin
	q := c.PriorQueue
	j := q.Job
	if !validReleaseDeletePair(c.Create, c.Delete, c.ProviderAbsence, c.ExpectedAllocationID) ||
		!preDeleteSnapshotMatchesReleaseCandidate(pin, c) ||
		!validPreviousKueueReservation(q) || q.Stage != KueuePodPlaced ||
		!j.KueueAdmitted || j.KueueAdmissionCondition.Status != "True" ||
		!validKueueCondition(j.KueueAdmissionCondition) || !validKueueCondition(j.KueueQuotaCondition) ||
		j.TenantID != c.Create.TenantID || j.WorkloadID != c.Create.WorkloadID ||
		j.JobTenantID != c.Create.TenantID || j.JobWorkloadID != c.Create.WorkloadID ||
		j.DesiredGeneration != c.Create.Generation || j.JobDesiredGeneration != c.Create.Generation ||
		j.PodOwnerJobUID != j.Job.UID ||
		c.PodAbsent != (KubernetesPodAbsentObservation{}) ||
		c.QuotaCleared != (KueueQuotaClearedObservation{}) ||
		c.ClaimUnallocated != (DRAClaimUnallocatedObservation{}) || c.ClaimAbsent != nil {
		return reject()
	}
	fresh, err := r.ObserveKubernetesReleaseSnapshot(ctx, q, c.PriorPodClaim)
	if err != nil {
		return ReleaseEvidenceCandidate{}, err
	}
	c.PodAbsent = fresh.PodAbsent
	c.QuotaCleared = fresh.QuotaCleared
	c.ClaimUnallocated = fresh.ClaimUnallocated
	if fresh.ClaimAbsent != (DRAClaimUIDAbsentObservation{}) {
		c.ClaimAbsent = &fresh.ClaimAbsent
	}
	if _, err := CorrelateReleaseEvidence(c); err != nil {
		return reject()
	}
	return c, nil
}

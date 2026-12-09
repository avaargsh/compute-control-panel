package provider

import (
	"context"
	"errors"
)

// KubernetesReleaseSnapshot contains correlated *API-object observations*
// from one read-only Kubernetes client. The Pod, queue and one of the mutually exclusive Claim observations are
// collected and rechecked in a second sweep so an intervening resourceVersion
// change cannot be silently joined as one stable snapshot.
//
// This is NOT an atomic snapshot, source attestation, physical device release,
// Pod termination, Provider finality, or an Allocation RELEASED decision.
type KubernetesReleaseSnapshot struct {
	PodAbsent        KubernetesPodAbsentObservation
	QuotaCleared     KueueQuotaClearedObservation
	ClaimUnallocated DRAClaimUnallocatedObservation
	ClaimAbsent      DRAClaimUIDAbsentObservation
}

// ObserveKubernetesReleaseSnapshot reads the historical Pod, Kueue queue and
// DRA Claim using the same caller-supplied KubernetesObservationReader.
// A deleted Claim requires an independent complete LIST-absence proof; GET 404
// by itself cannot establish old UID/name absence.
// Every source gets two consistent reads per sweep; the second sweep must
// agree exactly with the first. No Kubernetes writes are performed.
//
// The historical evidence and the HTTPS transport authority must be
// independently authenticated. Callers must not promote the returned
// structural facts to physical GPU deallocation, cost finality or RELEASED.
func (r *KubernetesObservationReader) ObserveKubernetesReleaseSnapshot(
	ctx context.Context,
	queue KueueQueueBindingEvidence,
	podClaim DRAPodClaimObservation,
) (KubernetesReleaseSnapshot, error) {
	reject := func() (KubernetesReleaseSnapshot, error) {
		return KubernetesReleaseSnapshot{}, ErrUncorrelatedReleaseEvidence
	}
	// Keep legacy entry points (including bound release evidence) pinned to
	// v1beta1. The explicit v1beta2 candidate has a separate result type.
	if r == nil || r.kueueAPIVersion != KueueAPIV1Beta1 {
		return reject()
	}
	return r.observeKubernetesReleaseSnapshot(ctx, queue, podClaim)
}

func (r *KubernetesObservationReader) observeKubernetesReleaseSnapshot(
	ctx context.Context,
	queue KueueQueueBindingEvidence,
	podClaim DRAPodClaimObservation,
) (KubernetesReleaseSnapshot, error) {
	reject := func() (KubernetesReleaseSnapshot, error) {
		return KubernetesReleaseSnapshot{}, ErrUncorrelatedReleaseEvidence
	}
	if ctx == nil || r == nil {
		return reject()
	}
	if err := ctx.Err(); err != nil {
		return KubernetesReleaseSnapshot{}, err
	}
	job := queue.Job
	if queue.Stage != KueuePodPlaced ||
		!validPreviousKueueReservation(queue) ||
		!validKubernetesRef(job.Pod) ||
		!job.PodScheduled || !validDRAIdentity(job.PodNodeName) ||
		podClaim.Pod != job.Pod ||
		podClaim.NodeName != job.PodNodeName ||
		!validKubeName(podClaim.PodClaimAlias) ||
		!validKubeName(podClaim.ConsumerContainer) ||
		!validPriorDRAAllocation(podClaim.Claim) ||
		podClaim.Claim.PodUID != job.Pod.UID ||
		podClaim.Claim.Claim.Namespace != job.Pod.Namespace {
		return reject()
	}
	collect := func() (KubernetesReleaseSnapshot, error) {
		pod, err := r.ObservePodUIDAbsent(ctx, job.Pod)
		if err != nil {
			return KubernetesReleaseSnapshot{}, err
		}
		quota, err := r.observeKueueQuotaCleared(ctx, queue)
		if err != nil {
			return KubernetesReleaseSnapshot{}, err
		}
		claim, err := r.ObserveDRAClaimUnallocated(ctx, podClaim.Claim)
		if err == nil {
			return KubernetesReleaseSnapshot{
				PodAbsent:        pod,
				QuotaCleared:     quota,
				ClaimUnallocated: claim,
			}, nil
		}
		// Only a first-GET HTTP 404 can authorize a bounded attempt to
		// corroborate old UID/name absence with complete namespace LISTs.
		// A still-allocated Claim, forbidden API, changed UID/RV or second-
		// read failure is not absence. 404 itself is never release proof.
		if !errors.Is(err, errKubernetesObjectNotFound) {
			return KubernetesReleaseSnapshot{}, err
		}
		absent, err := r.ObserveDRAClaimUIDAbsent(ctx, podClaim.Claim)
		if err != nil {
			return KubernetesReleaseSnapshot{}, err
		}
		return KubernetesReleaseSnapshot{
			PodAbsent:    pod,
			QuotaCleared: quota,
			ClaimAbsent:  absent,
		}, nil
	}
	first, err := collect()
	if err != nil {
		return reject()
	}
	second, err := collect()
	if err != nil || first != second {
		return reject()
	}
	return first, nil
}

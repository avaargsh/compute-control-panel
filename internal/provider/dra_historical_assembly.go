package provider

import "github.com/avaargsh/compute-control-panel/internal/operation"

// AssembleDRAHistoricalCandidate joins only stored facts. Its caller must
// authenticate the stores and their collector provenance independently. It
// supports the existing single non-shared device slice, and cannot assert
// live absence, driver execution, or release authority.
func AssembleDRAHistoricalCandidate(pin KueuePreDeleteDRASnapshot, queue KueueQueueBindingEvidence, create, remove operation.Operation, absence operation.Observation) (ReleaseEvidenceCandidate, error) {
	var zero ReleaseEvidenceCandidate
	if len(pin.Devices) != 1 || pin.Devices[0].ShareID != "" ||
		!queueHistoryMatchesSnapshot(pin, queue) ||
		!validReleaseDeletePair(create, remove, absence, create.AllocationID) {
		return zero, ErrUncorrelatedReleaseEvidence
	}
	pin = cloneKueuePreDeleteDRASnapshot(pin)
	candidate := ReleaseEvidenceCandidate{
		Create: create, Delete: remove, ProviderAbsence: absence,
		ExpectedAllocationID: create.AllocationID, PriorQueue: queue, PreDeleteSnapshot: &pin,
		PriorPodClaim: DRAPodClaimObservation{
			Pod: pin.Pod, NodeName: pin.NodeName, PodClaimAlias: pin.PodClaimAlias,
			ConsumerContainer: pin.ConsumerContainer,
			Claim:             DRAClaimObservation{Claim: pin.Claim, PodUID: pin.Pod.UID, Device: pin.Devices[0]},
		},
	}
	if !preDeleteSnapshotMatchesReleaseCandidate(pin, candidate) {
		return zero, ErrUncorrelatedReleaseEvidence
	}
	return candidate, nil
}

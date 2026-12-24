package provider

import (
	"context"
	"math"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

// KueuePinnedCapacityReservation is a logical reservation candidate tied to
// the immutable CREATE request and acknowledged Job UID. It is still
// structural evidence, not a persistent charge, Allocation state or permit.
// The stored pin and cluster mapping must be independently authenticated.
type KueuePinnedCapacityReservation struct {
	CreatePin   KueueCreatePin
	Reservation KueueCapacityReservationCandidate
}

// This is the existing context-aware CREATE pin lookup, not a new store.
// A missing record or a database error must never be treated as zero charge.
type kueueCapacityPinReader interface {
	GetCreatePinContext(context.Context, string, Request) (KueueCreatePin, bool, error)
}

func validCapacityCreateRequest(namespace string, req Request) bool {
	return validKubeName(namespace) && req.Validate() == nil && req.Kind == operation.Create &&
		req.DesiredGeneration <= math.MaxInt64 &&
		validDRAIdentity(req.TenantID) && validDRAIdentity(req.WorkloadID) &&
		validDRAIdentity(req.ProviderID) && validDRAIdentity(req.OperationID)
}

func capacityCreatePinMatches(namespace string, req Request, pin KueueCreatePin, source KueueV1Beta2QueueBindingCandidate) bool {
	job := source.Binding.Job
	return pin.Namespace == namespace && sameRequest(pin.Request, req) &&
		validKubeName(pin.Name) && acceptableJobUID(pin.UID) &&
		job.Job.Namespace == pin.Namespace && job.Job.Name == pin.Name && job.Job.UID == pin.UID &&
		job.TenantID == req.TenantID && job.WorkloadID == req.WorkloadID &&
		job.DesiredGeneration == req.DesiredGeneration
}

// AdvancePinnedKueueCapacityReservation reads the CREATE pin independently
// from the authenticated binding store, then advances the bounded v1beta2
// projection. The trusted caller supplies the exact CREATE request and
// namespace (not IDs reconstructed from the current Kubernetes observation),
// and authenticates the reader-to-cluster/Provider mapping separately.
// The pin is immutable, but it is not proof that the CREATE is still the
// current desired generation. This function performs no DB writes or
// Kubernetes I/O. A future ledger writer must check current authority and
// the prior reservation within the same transaction; this is NOT that CAS.
// Missing pins, mismatches, uncertain reads and invalid prior evidence return
// the prior unchanged. A caller must handle errors even for an empty prior.
// DB-bound read sequences use signed BIGINT range, not Kubernetes RVs.
func AdvancePinnedKueueCapacityReservation(ctx context.Context, pins kueueCapacityPinReader,
	namespace string, req Request, prior KueuePinnedCapacityReservation,
	source KueueV1Beta2QueueBindingCandidate, mapping KueueCapacityByteMapping,
	sequence uint64,
) (KueuePinnedCapacityReservation, error) {
	if ctx == nil || pins == nil || !validCapacityCreateRequest(namespace, req) ||
		sequence == 0 || sequence > math.MaxInt64 {
		return prior, ErrInvalidKueueObservation
	}
	if err := ctx.Err(); err != nil {
		return prior, err
	}
	pin, found, err := pins.GetCreatePinContext(ctx, namespace, req)
	if err != nil {
		return prior, err
	}
	if err := ctx.Err(); err != nil {
		return prior, err
	}
	if !found || !capacityCreatePinMatches(namespace, req, pin, source) {
		return prior, ErrOperationConflict
	}
	if prior != (KueuePinnedCapacityReservation{}) {
		if prior.CreatePin != pin || prior.Reservation == (KueueCapacityReservationCandidate{}) ||
			prior.Reservation.ReadSequence > math.MaxInt64 ||
			!capacityCreatePinMatches(namespace, req, pin, prior.Reservation.Source) {
			return prior, ErrOperationConflict
		}
	}
	next, err := AdvanceKueueV1Beta2CapacityReservation(prior.Reservation, source, mapping, sequence)
	if err != nil {
		return prior, err
	}
	return KueuePinnedCapacityReservation{CreatePin: pin, Reservation: next}, nil
}

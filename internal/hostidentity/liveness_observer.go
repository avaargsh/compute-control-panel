package hostidentity

import (
	"context"
	"errors"
	"time"
)

// ObserveHostLiveness composes independently authorized, route-pinned readers.
// The caller must provision both readers from trusted configuration, not
// from request-controlled endpoints or subjects. The database observation
// clock and Kubernetes reader clock must share a verified time basis.
// A second database read rejects intervening grant revocation, provider Drain,
// or changes to the observed session. This is not an atomic cross-system
// transaction or an admission/release permit.
func ObserveHostLiveness(ctx context.Context, scope ObservationScope,
	readHeartbeat func(context.Context) (HeartbeatObservation, error),
	readLease func(context.Context) (NodeLeaseEvidence, error),
	maxObservationAge time.Duration,
) (HostLiveness, error) {
	unknown := func(reason string) HostLiveness {
		return HostLiveness{ReasonCode: reason}
	}
	if ctx == nil || !scope.Valid() || readHeartbeat == nil || readLease == nil ||
		maxObservationAge <= 0 || maxObservationAge > 30*time.Second {
		return unknown("HOST_OBSERVER_POLICY_INVALID"), errors.New("invalid host observation policy")
	}
	ctx, cancel := context.WithTimeout(ctx, maxObservationAge)
	defer cancel()

	before, err := readHeartbeat(ctx)
	if err != nil {
		return unknown("HOST_HEARTBEAT_READ_FAILED"), err
	}
	if err := ctx.Err(); err != nil {
		return unknown("HOST_OBSERVATION_CANCELLED"), err
	}
	if before.Scope != scope || before.Epoch <= 0 || before.Sequence <= 0 || before.ObservedAt.IsZero() ||
		before.Freshness.State != HeartbeatFresh || before.LastRecordedAt.IsZero() ||
		before.LastRecordedAt.After(before.ObservedAt) || !before.ObservedAt.Before(before.Freshness.ExpiresAt) {
		return unknown("HOST_HEARTBEAT_NOT_FRESH"), nil
	}
	lease, err := readLease(ctx)
	if err != nil {
		return unknown("NODE_LEASE_READ_FAILED"), err
	}
	if err := ctx.Err(); err != nil {
		return unknown("HOST_OBSERVATION_CANCELLED"), err
	}
	after, err := readHeartbeat(ctx)
	if err != nil {
		return unknown("HOST_HEARTBEAT_RECHECK_FAILED"), err
	}
	if err := ctx.Err(); err != nil {
		return unknown("HOST_OBSERVATION_CANCELLED"), err
	}
	if after.Scope != scope || after.Epoch != before.Epoch || after.Sequence != before.Sequence ||
		!after.LastRecordedAt.Equal(before.LastRecordedAt) ||
		!after.Freshness.ExpiresAt.Equal(before.Freshness.ExpiresAt) {
		return unknown("HOST_SESSION_CHANGED_DURING_READ"), nil
	}
	if after.ObservedAt.Before(before.ObservedAt) ||
		lease.ObservedAt.Before(before.ObservedAt) || lease.ObservedAt.After(after.ObservedAt) ||
		!after.ObservedAt.Before(before.ObservedAt.Add(maxObservationAge)) {
		return unknown("HOST_OBSERVATION_BRACKET_INVALID"), nil
	}
	result := CorrelateHostLiveness(scope, after, lease, after.ObservedAt, maxObservationAge)
	if result.Corroborated {
		if bound := before.ObservedAt.Add(maxObservationAge); bound.Before(result.ExpiresAt) {
			result.ExpiresAt = bound
		}
		result.receipt = HostLivenessReceipt{scope: scope, epoch: after.Epoch, sequence: after.Sequence, recordedAt: after.LastRecordedAt, nodeVersion: lease.NodeResourceVersion, leaseUID: lease.LeaseUID, leaseVersion: lease.LeaseResourceVersion, observedAt: after.ObservedAt, expiresAt: result.ExpiresAt}
	}
	return result, nil
}

package hostidentity

import "time"

// ObservationScope carries only the public identity tuple of an independently
// authorized immutable binding; it is not an authorization credential.
type ObservationScope struct {
	TenantID     string
	HostID       string
	ProviderID   string
	ClusterScope string
	NodeUID      string
}

func (s ObservationScope) Valid() bool {
	return validIdentity(s.TenantID) && validIdentity(s.HostID) &&
		validIdentity(s.ProviderID) && validIdentity(s.ClusterScope) && validIdentity(s.NodeUID)
}

type HeartbeatObservation struct {
	Scope          ObservationScope
	Epoch          int64
	Sequence       int64
	ObservedAt     time.Time
	LastRecordedAt time.Time
	Freshness      HeartbeatFreshness
}

type NodeLeaseEvidence struct {
	Scope                ObservationScope
	ObservedAt           time.Time
	ExpiresAt            time.Time
	NodeResourceVersion  string
	LeaseUID             string
	LeaseResourceVersion string
	Fresh                bool
}

type HostLiveness struct {
	Corroborated bool
	ReasonCode   string
	ExpiresAt    time.Time
	receipt      HostLivenessReceipt
}

// CorrelateHostLiveness combines trusted read-side snapshots only. Clocks
// must share an independently verified time basis; future evidence is
// rejected rather than compensated. MaxObservationAge bounds cached reads
// independently of source expiration. This does not authorize scheduling,
// capacity, allocation release, or cost finalization.
func CorrelateHostLiveness(expected ObservationScope, heartbeat HeartbeatObservation, lease NodeLeaseEvidence, now time.Time, maxObservationAge time.Duration) HostLiveness {
	unknown := func(reason string) HostLiveness {
		return HostLiveness{ReasonCode: reason}
	}
	if !expected.Valid() || now.IsZero() || maxObservationAge <= 0 {
		return unknown("HOST_LIVENESS_POLICY_INVALID")
	}
	if heartbeat.Scope != expected || lease.Scope != expected {
		return unknown("HOST_LIVENESS_SCOPE_MISMATCH")
	}
	if heartbeat.Epoch <= 0 || heartbeat.Sequence <= 0 || heartbeat.Freshness.State != HeartbeatFresh ||
		heartbeat.LastRecordedAt.IsZero() || heartbeat.LastRecordedAt.After(heartbeat.ObservedAt) {
		return unknown("HOST_HEARTBEAT_NOT_FRESH")
	}
	if !lease.Fresh || !validIdentity(lease.NodeResourceVersion) ||
		!validIdentity(lease.LeaseUID) || !validIdentity(lease.LeaseResourceVersion) {
		return unknown("NODE_LEASE_NOT_FRESH")
	}
	expiry := heartbeat.Freshness.ExpiresAt
	if lease.ExpiresAt.Before(expiry) {
		expiry = lease.ExpiresAt
	}
	for _, observed := range []time.Time{heartbeat.ObservedAt, lease.ObservedAt} {
		if observed.IsZero() || observed.After(now) || !now.Before(observed.Add(maxObservationAge)) {
			return unknown("HOST_OBSERVATION_WINDOW_INVALID")
		}
		if bound := observed.Add(maxObservationAge); bound.Before(expiry) {
			expiry = bound
		}
	}
	if !now.Before(expiry) {
		return unknown("HOST_LIVENESS_EXPIRED")
	}
	return HostLiveness{Corroborated: true, ExpiresAt: expiry}
}

package hostidentity

import "time"

type HeartbeatFreshnessState string

const (
	HeartbeatFresh   HeartbeatFreshnessState = "FRESH"
	HeartbeatStale   HeartbeatFreshnessState = "STALE"
	HeartbeatUnknown HeartbeatFreshnessState = "UNKNOWN"
)

// HeartbeatFreshness describes an already-loaded durable session receipt.
// It is not a scheduler decision, authorization, or proof of hardware health.
type HeartbeatFreshness struct {
	State      HeartbeatFreshnessState
	ReasonCode string
	ExpiresAt  time.Time
}

// AssessHeartbeatFreshness requires the independently resolved immutable
// binding, the latest durable session, and authoritative database time.
// The caller must independently check Provider state and subject revocation.
// This pure projection never extends a receipt or releases an allocation.
func AssessHeartbeatFreshness(expected Binding, current SessionFence, now time.Time, maxAge time.Duration) HeartbeatFreshness {
	unknown := func(reason string) HeartbeatFreshness {
		return HeartbeatFreshness{State: HeartbeatUnknown, ReasonCode: reason}
	}
	if maxAge <= 0 {
		return unknown("HOST_HEARTBEAT_POLICY_INVALID")
	}
	if expected != current.Binding || !validSessionSnapshot(current, now) {
		return unknown("HOST_SESSION_INVALID")
	}
	if current.LastSequence == 0 {
		return unknown("HOST_HEARTBEAT_MISSING")
	}
	expiry := current.LastRecordedAt.Add(maxAge)
	reason := "HOST_HEARTBEAT_STALE"
	if !expiry.Before(current.ExpiresAt) {
		expiry = current.ExpiresAt
		reason = "HOST_SESSION_EXPIRED"
	}
	if !now.Before(expiry) {
		return HeartbeatFreshness{State: HeartbeatStale, ReasonCode: reason, ExpiresAt: expiry}
	}
	return HeartbeatFreshness{State: HeartbeatFresh, ExpiresAt: expiry}
}

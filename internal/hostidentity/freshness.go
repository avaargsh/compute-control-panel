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
	return AssessReceiptFreshness(current.Epoch, current.LastSequence, current.IssuedAt, current.ExpiresAt, current.LastRecordedAt, now, maxAge)
}

// AssessReceiptFreshness projects sanitized receipt timestamps from an already
// authorized and structurally validated persistent snapshot. It never
// authenticates a session, validates its digest, or grants capacity.
func AssessReceiptFreshness(epoch, sequence int64, issued, expires, recorded, now time.Time, maxAge time.Duration) HeartbeatFreshness {
	unknown := func(reason string) HeartbeatFreshness {
		return HeartbeatFreshness{State: HeartbeatUnknown, ReasonCode: reason}
	}
	if maxAge <= 0 {
		return unknown("HOST_HEARTBEAT_POLICY_INVALID")
	}
	if epoch <= 0 || sequence < 0 || now.IsZero() || issued.IsZero() || expires.IsZero() ||
		!issued.Before(expires) || now.Before(issued) {
		return unknown("HOST_SESSION_INVALID")
	}
	if sequence == 0 {
		if !recorded.IsZero() {
			return unknown("HOST_SESSION_INVALID")
		}
		return unknown("HOST_HEARTBEAT_MISSING")
	}
	if recorded.IsZero() || recorded.Before(issued) || !recorded.Before(expires) || now.Before(recorded) {
		return unknown("HOST_SESSION_INVALID")
	}
	expiry := recorded.Add(maxAge)
	reason := "HOST_HEARTBEAT_STALE"
	if !expiry.Before(expires) {
		expiry = expires
		reason = "HOST_SESSION_EXPIRED"
	}
	if !now.Before(expiry) {
		return HeartbeatFreshness{State: HeartbeatStale, ReasonCode: reason, ExpiresAt: expiry}
	}
	return HeartbeatFreshness{State: HeartbeatFresh, ExpiresAt: expiry}
}

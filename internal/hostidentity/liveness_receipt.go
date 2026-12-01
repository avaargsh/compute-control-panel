package hostidentity

import "time"

// HostLivenessReceipt binds the successful heartbeat/Lease/heartbeat read to
// its exact source identities and validity window. Its zero value is invalid.
// It is not a signature, project grant, hardware proof or revocation fence.
type HostLivenessReceipt struct {
	scope                               ObservationScope
	epoch, sequence                     int64
	recordedAt                          time.Time
	nodeVersion, leaseUID, leaseVersion string
	observedAt, expiresAt               time.Time
}

// Receipt returns a bracketed observation only, not a bare correlation.
func (l HostLiveness) Receipt() (HostLivenessReceipt, bool) {
	r := l.receipt
	if !l.Corroborated || !l.ExpiresAt.Equal(r.expiresAt) || !r.valid() {
		return HostLivenessReceipt{}, false
	}
	return r, true
}

func (r HostLivenessReceipt) valid() bool {
	return r.scope.Valid() && r.epoch > 0 && r.sequence > 0 && !r.recordedAt.IsZero() &&
		!r.observedAt.IsZero() && !r.recordedAt.After(r.observedAt) && r.observedAt.Before(r.expiresAt) &&
		validIdentity(r.nodeVersion) && validIdentity(r.leaseUID) && validIdentity(r.leaseVersion)
}

// Window returns the original observation interval for the exact expected
// host binding. The caller must separately authorize the consumer project
// and resolve the Provider's physical cluster UID mapping.
func (r HostLivenessReceipt) Window(expected ObservationScope, now time.Time) (time.Time, time.Time, bool) {
	if !r.valid() || r.scope != expected || now.IsZero() || now.Before(r.observedAt) || !now.Before(r.expiresAt) {
		return time.Time{}, time.Time{}, false
	}
	return r.observedAt, r.expiresAt, true
}

// RecheckHostLivenessReceipt compares independently reread source facts.
// Collection timestamps may advance, but the initial observation's deadline
// cannot be extended. Always obtain current through a fresh authorized read.
// This is not an atomic cross-system transaction or an admission permit.
func RecheckHostLivenessReceipt(expected ObservationScope, first, current HostLivenessReceipt, now time.Time) (HostLivenessReceipt, bool) {
	if _, _, ok := first.Window(expected, now); !ok {
		return HostLivenessReceipt{}, false
	}
	if _, _, ok := current.Window(expected, now); !ok {
		return HostLivenessReceipt{}, false
	}
	if current.observedAt.Before(first.observedAt) || first.epoch != current.epoch || first.sequence != current.sequence ||
		!first.recordedAt.Equal(current.recordedAt) || first.nodeVersion != current.nodeVersion ||
		first.leaseUID != current.leaseUID || first.leaseVersion != current.leaseVersion {
		return HostLivenessReceipt{}, false
	}
	if current.expiresAt.Before(first.expiresAt) {
		first.expiresAt = current.expiresAt
	}
	return first, true
}

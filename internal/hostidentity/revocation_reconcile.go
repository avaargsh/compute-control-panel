package hostidentity

import (
	"context"
	"crypto/x509"
	"math"
	"time"
)

// ReconcileHostRevocationCheckpoint repairs a single-version gap after the
// independent authority commits but the primary fails to catch up. expected
// MUST be obtained from the separately authenticated authority, never from
// primary or an untrusted request. The authority is read-only here.
// Neither missing state, a multi-version gap, nor same-version disagreement
// is repaired automatically. A failure can leave primary advanced (e.g. an
// ambiguous commit or a later authority update); callers must reload rather
// than roll back. Success is a point-in-time observation, not runtime readiness
// or an atomic transaction across both databases.
func ReconcileHostRevocationCheckpoint(ctx context.Context, primary HostRevocationCheckpointAuthority, authority HostRevocationCheckpointReader, expected HostRevocationCheckpointAnchor, issuers []*x509.Certificate, now time.Time) (HostRevocationCheckpointAnchor, error) {
	var zero HostRevocationCheckpointAnchor
	if ctx == nil || ctx.Err() != nil || primary == nil || authority == nil ||
		expected.Revision <= 0 || expected.Digest == zero.Digest || now.IsZero() {
		return zero, ErrHostCredential
	}
	loadExpected := func(reader HostRevocationCheckpointReader) (HostRevocationCheckpoint, error) {
		value, err := reader.Load(ctx)
		if err != nil || ctx.Err() != nil {
			return HostRevocationCheckpoint{}, ErrHostRevocationCheckpointAuthority
		}
		if value.Anchor != expected {
			return HostRevocationCheckpoint{}, ErrHostRevocationCheckpointConflict
		}
		verified, err := BuildHostRevocationCheckpoint(value.Anchor.Revision, value.DER, issuers, now)
		if err != nil || verified.Anchor != value.Anchor {
			return HostRevocationCheckpoint{}, ErrHostCredential
		}
		return verified, nil
	}
	target, err := loadExpected(authority)
	if err != nil {
		return zero, err
	}
	current, err := primary.Load(ctx)
	if err != nil || ctx.Err() != nil {
		return zero, ErrHostRevocationCheckpointAuthority
	}
	if current.Anchor.Revision <= 0 || current.Anchor.Digest == zero.Digest {
		return zero, ErrHostCredential
	}
	oldDER, digest, err := canonicalHostRevocationBundle(current.DER)
	if err != nil || digest != current.Anchor.Digest {
		return zero, ErrHostCredential
	}
	if current.Anchor != expected {
		if current.Anchor.Revision == math.MaxInt64 ||
			current.Anchor.Revision+1 != expected.Revision || current.Anchor.Digest == expected.Digest {
			return zero, ErrHostRevocationCheckpointConflict
		}
		if _, err := NewHostCredentialRevocationListStoreFromCheckpoint(target.DER, oldDER, issuers, now); err != nil {
			return zero, ErrHostCredential
		}
		// Recheck the independent committed anchor before touching primary.
		if _, err := loadExpected(authority); err != nil {
			return zero, err
		}
		confirmed, err := primary.CompareAndSwap(ctx, current.Anchor, target)
		if err != nil {
			return zero, ErrHostRevocationCheckpointAuthority
		}
		if !confirmed {
			return zero, ErrHostRevocationCheckpointConflict
		}
	}
	if _, err := loadExpected(primary); err != nil {
		return zero, err
	}
	if _, err := loadExpected(authority); err != nil {
		return zero, err
	}
	return expected, nil
}

package hostidentity

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"math"
	"sort"
	"time"
)

var (
	ErrHostRevocationCheckpointConflict  = errors.New("host revocation checkpoint conflict")
	ErrHostRevocationCheckpointAuthority = errors.New("host revocation checkpoint authority unavailable or commit unconfirmed")
)

// HostRevocationCheckpointAnchor binds an authority revision to the canonical
// DER bundle digest. The expected anchor must come from a trusted source,
// independently of untrusted incoming CRL bytes.
type HostRevocationCheckpointAnchor struct {
	Revision int64
	Digest   [sha256.Size]byte
}

type HostRevocationCheckpoint struct {
	Anchor HostRevocationCheckpointAnchor
	DER    [][]byte
}

// HostRevocationCheckpointReader exposes only committed checkpoint reads.
type HostRevocationCheckpointReader interface {
	Load(context.Context) (HostRevocationCheckpoint, error)
}

// HostRevocationCheckpointAuthority is the trusted persistence boundary.
// Load must read the committed anchor and exact bundle together. CompareAndSwap
// must atomically match both revision and digest, and may return true only
// after confirmed durable commit. A false result without error is a conflict;
// errors may represent an ambiguous commit and require a trusted reload.
// Implementations must isolate storage, enforce the CAS transaction, and
// protect against authority rollback. No implementation is supplied here.
type HostRevocationCheckpointAuthority interface {
	HostRevocationCheckpointReader
	CompareAndSwap(context.Context, HostRevocationCheckpointAnchor, HostRevocationCheckpoint) (bool, error)
}

// LoadHostRevocationCheckpointStore constructs a live verifier only from the
// exact committed checkpoint independently pinned by the caller. A signed but
// older database snapshot is insufficient. The expected anchor MUST NOT be
// derived from this reader. This is a point-in-time check, not a refresh fence.
func LoadHostRevocationCheckpointStore(ctx context.Context, reader HostRevocationCheckpointReader, expected HostRevocationCheckpointAnchor, issuers []*x509.Certificate, now time.Time) (*HostCredentialRevocationListStore, error) {
	var zero HostRevocationCheckpointAnchor
	if ctx == nil || ctx.Err() != nil || reader == nil || expected.Revision <= 0 || expected.Digest == zero.Digest || now.IsZero() {
		return nil, ErrHostCredential
	}
	committed, err := reader.Load(ctx)
	if err != nil {
		return nil, ErrHostRevocationCheckpointAuthority
	}
	if committed.Anchor != expected {
		return nil, ErrHostRevocationCheckpointConflict
	}
	der, digest, err := canonicalHostRevocationBundle(committed.DER)
	if err != nil || digest != expected.Digest {
		return nil, ErrHostCredential
	}
	store, err := NewHostCredentialRevocationListStore(der, issuers, now)
	if err != nil {
		return nil, ErrHostCredential
	}
	if ctx.Err() != nil {
		return nil, ErrHostRevocationCheckpointAuthority
	}
	return store, nil
}

// BuildHostRevocationCheckpoint prepares a current signed bundle for explicit
// trusted provisioning. It does not create an authority or initialize storage.
func BuildHostRevocationCheckpoint(revision int64, encoded [][]byte, issuers []*x509.Certificate, now time.Time) (HostRevocationCheckpoint, error) {
	if revision <= 0 {
		return HostRevocationCheckpoint{}, ErrHostCredential
	}
	der, digest, err := canonicalHostRevocationBundle(encoded)
	if err != nil {
		return HostRevocationCheckpoint{}, ErrHostCredential
	}
	if _, err := NewHostCredentialRevocationListStore(der, issuers, now); err != nil {
		return HostRevocationCheckpoint{}, ErrHostCredential
	}
	return HostRevocationCheckpoint{
		Anchor: HostRevocationCheckpointAnchor{Revision: revision, Digest: digest},
		DER:    der,
	}, nil
}

// PublishHostRevocationCheckpoint validates a proposed bundle against the
// actual committed checkpoint, not a caller-provided previous CRL. It never
// bootstraps missing state, silently retries a CAS conflict, or returns a live
// verifier. Exact current replay is a read-only no-op. Other successes require
// confirmed CAS. Runtime refresh and external monotonic trust are separate.
func PublishHostRevocationCheckpoint(ctx context.Context, authority HostRevocationCheckpointAuthority, expected HostRevocationCheckpointAnchor, encoded [][]byte, issuers []*x509.Certificate, now time.Time) (HostRevocationCheckpointAnchor, error) {
	var zero HostRevocationCheckpointAnchor
	if ctx == nil || ctx.Err() != nil || authority == nil || expected.Revision <= 0 || expected.Digest == zero.Digest || now.IsZero() {
		return zero, ErrHostCredential
	}
	committed, err := authority.Load(ctx)
	if err != nil {
		return zero, ErrHostRevocationCheckpointAuthority
	}
	if committed.Anchor != expected {
		return zero, ErrHostRevocationCheckpointConflict
	}
	previous, digest, err := canonicalHostRevocationBundle(committed.DER)
	if err != nil || digest != expected.Digest {
		return zero, ErrHostCredential
	}
	next, digest, err := canonicalHostRevocationBundle(encoded)
	if err != nil {
		return zero, ErrHostCredential
	}
	if _, err := NewHostCredentialRevocationListStoreFromCheckpoint(next, previous, issuers, now); err != nil {
		return zero, ErrHostCredential
	}
	if ctx.Err() != nil {
		return zero, ErrHostRevocationCheckpointAuthority
	}
	if digest == expected.Digest {
		return expected, nil
	}
	if expected.Revision == math.MaxInt64 {
		return zero, ErrHostCredential
	}
	candidate := HostRevocationCheckpoint{
		Anchor: HostRevocationCheckpointAnchor{Revision: expected.Revision + 1, Digest: digest},
		DER:    next,
	}
	confirmed, err := authority.CompareAndSwap(ctx, expected, candidate)
	if err != nil {
		return zero, ErrHostRevocationCheckpointAuthority
	}
	if !confirmed {
		return zero, ErrHostRevocationCheckpointConflict
	}
	return candidate.Anchor, nil
}

// Canonical digest covers an unambiguous, bounded, issuer-ordered DER bundle.
// Reject trailing bytes even if an underlying parser were to accept them.
func canonicalHostRevocationBundle(encoded [][]byte) ([][]byte, [sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	lists, err := ParseHostCredentialRevocationLists(encoded)
	if err != nil {
		return nil, digest, ErrHostCredential
	}
	for i, list := range lists {
		if !bytes.Equal(list.Raw, encoded[i]) {
			return nil, digest, ErrHostCredential
		}
	}
	sort.Slice(lists, func(i, j int) bool {
		return bytes.Compare(lists[i].RawIssuer, lists[j].RawIssuer) < 0
	})
	hash := sha256.New()
	_, _ = hash.Write([]byte("ccp.host-revocation-checkpoint.v1\x00"))
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(lists)))
	_, _ = hash.Write(length[:])
	der := make([][]byte, 0, len(lists))
	for _, list := range lists {
		raw := append([]byte(nil), list.Raw...)
		binary.BigEndian.PutUint32(length[:], uint32(len(raw)))
		_, _ = hash.Write(length[:])
		_, _ = hash.Write(raw)
		der = append(der, raw)
	}
	copy(digest[:], hash.Sum(nil))
	return der, digest, nil
}

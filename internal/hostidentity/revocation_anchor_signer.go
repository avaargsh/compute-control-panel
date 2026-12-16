package hostidentity

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"time"
)

// HostRevocationAnchorSigner reads and signs the actual committed checkpoint
// from a separately provisioned authority. The reader, key and scope are
// trusted configuration, never request-supplied. A caller can request a
// challenge proof but cannot select its anchor or advance authority state.
// The signer is not a network service or a rollback-resistant storage device.
type HostRevocationAnchorSigner struct {
	reader  HostRevocationCheckpointReader
	key     ed25519.PrivateKey
	scope   string
	issuers []*x509.Certificate
	clock   func() time.Time
}

var _ HostRevocationSignedAnchorSource = (*HostRevocationAnchorSigner)(nil)

func NewHostRevocationAnchorSigner(reader HostRevocationCheckpointReader, key ed25519.PrivateKey, scope string, issuers []*x509.Certificate, clock func() time.Time) (*HostRevocationAnchorSigner, error) {
	if reader == nil || len(key) != ed25519.PrivateKeySize ||
		!hostRevocationAnchorScope.MatchString(scope) || clock == nil {
		return nil, ErrHostCredential
	}
	if !bytes.Equal(key, ed25519.NewKeyFromSeed(key[:ed25519.SeedSize])) {
		return nil, ErrHostCredential
	}
	copied, err := parseHostCredentialRevocationIssuers(issuers)
	if err != nil {
		return nil, ErrHostCredential
	}
	return &HostRevocationAnchorSigner{
		reader: reader, key: append(ed25519.PrivateKey(nil), key...), scope: scope,
		issuers: copied, clock: clock,
	}, nil
}

// ReadAnchor signs a complete, current, validly signed persisted checkpoint
// after checking its canonical digest. No caller-selected anchor is accepted.
// The backing store must be independent of the runtime checkpoint database.
func (s *HostRevocationAnchorSigner) ReadAnchor(ctx context.Context, scope string, nonce [32]byte) (HostRevocationAnchorProof, error) {
	if s == nil || s.reader == nil || ctx == nil || ctx.Err() != nil ||
		scope != s.scope || nonce == ([32]byte{}) {
		return HostRevocationAnchorProof{}, ErrHostCredential
	}
	checkpoint, err := s.reader.Load(ctx)
	if err != nil || ctx.Err() != nil {
		return HostRevocationAnchorProof{}, ErrHostRevocationCheckpointAuthority
	}
	now := s.clock()
	verified, err := BuildHostRevocationCheckpoint(checkpoint.Anchor.Revision, checkpoint.DER, s.issuers, now)
	if err != nil || verified.Anchor != checkpoint.Anchor {
		return HostRevocationAnchorProof{}, ErrHostCredential
	}
	if ctx.Err() != nil {
		return HostRevocationAnchorProof{}, ErrHostRevocationCheckpointAuthority
	}
	return SignHostRevocationAnchorProof(s.key, s.scope, nonce, verified.Anchor)
}

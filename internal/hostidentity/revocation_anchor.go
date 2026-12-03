package hostidentity

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/binary"
	"regexp"
	"time"
)

var hostRevocationAnchorScope = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$")

// HostRevocationAnchorProof is a challenge-bound statement from an independent
// authority. The signature authenticates the scope, nonce, revision and digest.
type HostRevocationAnchorProof struct {
	Anchor    HostRevocationCheckpointAnchor
	Signature [ed25519.SignatureSize]byte
}

// HostRevocationSignedAnchorSource must obtain a fresh proof from an independent
// trusted authority that reads its own latest committed anchor. It must not
// derive the anchor from the checkpoint database or accept a caller-selected
// anchor. No transport, signer service or durable anchor backend is provided.
type HostRevocationSignedAnchorSource interface {
	ReadAnchor(context.Context, string, [32]byte) (HostRevocationAnchorProof, error)
}

func hostRevocationAnchorMessage(scope string, nonce [32]byte, anchor HostRevocationCheckpointAnchor) ([]byte, error) {
	if !hostRevocationAnchorScope.MatchString(scope) || nonce == ([32]byte{}) ||
		anchor.Revision <= 0 || anchor.Digest == ([32]byte{}) {
		return nil, ErrHostCredential
	}
	message := append([]byte(nil), "ccp.host-revocation-anchor-proof.v1\x00"...)
	message = binary.BigEndian.AppendUint32(message, uint32(len(scope)))
	message = append(message, scope...)
	message = append(message, nonce[:]...)
	message = binary.BigEndian.AppendUint64(message, uint64(anchor.Revision))
	message = append(message, anchor.Digest[:]...)
	return message, nil
}

// SignHostRevocationAnchorProof is a signing primitive for an independent
// trusted service. The caller must select the actual latest anchor from its
// protected state; this function does not establish its freshness by itself.
func SignHostRevocationAnchorProof(key ed25519.PrivateKey, scope string, nonce [32]byte, anchor HostRevocationCheckpointAnchor) (HostRevocationAnchorProof, error) {
	if len(key) != ed25519.PrivateKeySize {
		return HostRevocationAnchorProof{}, ErrHostCredential
	}
	message, err := hostRevocationAnchorMessage(scope, nonce, anchor)
	if err != nil {
		return HostRevocationAnchorProof{}, ErrHostCredential
	}
	proof := HostRevocationAnchorProof{Anchor: anchor}
	copy(proof.Signature[:], ed25519.Sign(key, message))
	return proof, nil
}

// LoadHostRevocationStoreFromSignedAnchor requires a fresh random challenge and
// a separately provisioned public key and deployment scope before loading the
// exact matching committed CRL checkpoint. Replay of an older proof fails.
// A trusted signer that has itself been rolled back can still sign stale state;
// the independent authority's persistence and monotonicity remain prerequisites.
// This is startup validation only, not an in-flight request refresh fence.
func LoadHostRevocationStoreFromSignedAnchor(ctx context.Context, reader HostRevocationCheckpointReader, source HostRevocationSignedAnchorSource, key ed25519.PublicKey, scope string, issuers []*x509.Certificate, now time.Time) (*HostCredentialRevocationListStore, error) {
	if ctx == nil || ctx.Err() != nil || reader == nil || source == nil ||
		len(key) != ed25519.PublicKeySize || !hostRevocationAnchorScope.MatchString(scope) || now.IsZero() {
		return nil, ErrHostCredential
	}
	// The external source must honor cancellation. Do not accept a response
	// after the bounded challenge/load operation has been cancelled.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil || nonce == ([32]byte{}) {
		return nil, ErrHostRevocationCheckpointAuthority
	}
	proof, err := source.ReadAnchor(ctx, scope, nonce)
	if err != nil || ctx.Err() != nil {
		return nil, ErrHostRevocationCheckpointAuthority
	}
	message, err := hostRevocationAnchorMessage(scope, nonce, proof.Anchor)
	if err != nil || !ed25519.Verify(key, message, proof.Signature[:]) {
		return nil, ErrHostCredential
	}
	return LoadHostRevocationCheckpointStore(ctx, reader, proof.Anchor, issuers, now)
}

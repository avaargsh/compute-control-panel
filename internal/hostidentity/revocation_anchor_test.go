package hostidentity

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"testing"
	"time"
)

type signedAnchorSourceFunc func(context.Context, string, [32]byte) (HostRevocationAnchorProof, error)

func (f signedAnchorSourceFunc) ReadAnchor(ctx context.Context, scope string, nonce [32]byte) (HostRevocationAnchorProof, error) {
	return f(ctx, scope, nonce)
}

func TestHostRevocationSignedAnchorChallenge(t *testing.T) {
	f := newHostCredentialRevocationFixture(t)
	issuers := []*x509.Certificate{f.issuer}
	raw := f.crlNumber(t, f.issuer, f.key, 3, f.now.Add(-time.Minute), f.now.Add(time.Hour), 42)
	checkpoint, err := BuildHostRevocationCheckpoint(3, [][]byte{raw}, issuers, f.now)
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherPub, otherKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const scope = "ccp-preview-host-crl"
	reader := &checkpointAuthorityFixture{value: checkpoint}
	var firstProof HostRevocationAnchorProof
	source := signedAnchorSourceFunc(func(_ context.Context, scope string, nonce [32]byte) (HostRevocationAnchorProof, error) {
		proof, err := SignHostRevocationAnchorProof(key, scope, nonce, checkpoint.Anchor)
		firstProof = proof
		return proof, err
	})
	store, err := LoadHostRevocationStoreFromSignedAnchor(context.Background(), reader, source, pub, scope, issuers, f.now)
	if err != nil || store == nil {
		t.Fatalf("fresh signed anchor rejected: %v", err)
	}
	if _, err := store.VerifyHostCredential([][]byte{f.leafDER}, f.roots, "ccp.example", f.now); err == nil {
		t.Fatal("revoked certificate accepted after signed startup")
	}
	for _, tc := range []struct {
		name   string
		key    ed25519.PublicKey
		source signedAnchorSourceFunc
	}{
		{"replay", pub, func(context.Context, string, [32]byte) (HostRevocationAnchorProof, error) {
			return firstProof, nil
		}},
		{"wrong-pinned-key", otherPub, source},
		{"wrong-signer", pub, func(_ context.Context, scope string, nonce [32]byte) (HostRevocationAnchorProof, error) {
			return SignHostRevocationAnchorProof(otherKey, scope, nonce, checkpoint.Anchor)
		}},
		{"wrong-scope", pub, func(_ context.Context, scope string, nonce [32]byte) (HostRevocationAnchorProof, error) {
			return SignHostRevocationAnchorProof(key, scope+"-foreign", nonce, checkpoint.Anchor)
		}},
		{"tampered-revision", pub, func(_ context.Context, scope string, nonce [32]byte) (HostRevocationAnchorProof, error) {
			proof, err := SignHostRevocationAnchorProof(key, scope, nonce, checkpoint.Anchor)
			proof.Anchor.Revision++
			return proof, err
		}},
		{"unavailable", pub, func(context.Context, string, [32]byte) (HostRevocationAnchorProof, error) {
			return HostRevocationAnchorProof{}, errors.New("authority unavailable")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := LoadHostRevocationStoreFromSignedAnchor(context.Background(), reader, tc.source, tc.key, scope, issuers, f.now)
			if err == nil || store != nil {
				t.Fatal("untrusted or replayed anchor accepted")
			}
		})
	}
	older := f.crlNumber(t, f.issuer, f.key, 2, f.now.Add(-time.Minute), f.now.Add(time.Hour))
	reader.value, err = BuildHostRevocationCheckpoint(2, [][]byte{older}, issuers, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if store, err := LoadHostRevocationStoreFromSignedAnchor(context.Background(), reader, source, pub, scope, issuers, f.now); err == nil || store != nil {
		t.Fatal("older database checkpoint accepted against fresh latest anchor")
	}
}

func TestHostRevocationAnchorSignerReadsCommittedScope(t *testing.T) {
	f := newHostCredentialRevocationFixture(t)
	issuers := []*x509.Certificate{f.issuer}
	raw := f.crlNumber(t, f.issuer, f.key, 3, f.now.Add(-time.Minute), f.now.Add(time.Hour), 42)
	current, err := BuildHostRevocationCheckpoint(3, [][]byte{raw}, issuers, f.now)
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	authority := &checkpointAuthorityFixture{value: current}
	const scope = "test-host-crl"
	clock := f.now
	signer, err := NewHostRevocationAnchorSigner(authority, key, scope, issuers, func() time.Time { return clock })
	if err != nil {
		t.Fatal(err)
	}
	// Constructor retains its own key bytes.
	key[0] ^= 1
	ctx := context.Background()
	var nonce [32]byte
	nonce[0] = 1
	proof, err := signer.ReadAnchor(ctx, scope, nonce)
	message, msgErr := hostRevocationAnchorMessage(scope, nonce, current.Anchor)
	if err != nil || msgErr != nil || proof.Anchor != current.Anchor || !ed25519.Verify(pub, message, proof.Signature[:]) {
		t.Fatalf("signer did not sign committed anchor: %v", err)
	}
	if _, err := signer.ReadAnchor(ctx, "other-scope", nonce); err == nil {
		t.Fatal("signer signed foreign scope")
	}
	if _, err := signer.ReadAnchor(ctx, scope, [32]byte{}); err == nil {
		t.Fatal("signer signed zero challenge")
	}
	clock = f.now.Add(time.Hour)
	if _, err := signer.ReadAnchor(ctx, scope, nonce); err == nil {
		t.Fatal("signer signed expired checkpoint")
	}
	clock = f.now
	authority.value.DER = nil
	if _, err := signer.ReadAnchor(ctx, scope, nonce); err == nil {
		t.Fatal("signer signed malformed persisted checkpoint")
	}
	if authority.writes != 0 {
		t.Fatal("signer mutated checkpoint authority")
	}
}

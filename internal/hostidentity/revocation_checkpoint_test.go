package hostidentity

import (
	"crypto/x509"
	"testing"
	"time"
)

func TestHostRevocationCheckpointRejectsRestartRollback(t *testing.T) {
	f := newHostCredentialRevocationFixture(t)
	issuers := []*x509.Certificate{f.issuer}
	// The previously committed checkpoint has expired. It is a historical
	// monotonicity boundary, never an acceptable live verification snapshot.
	checkpoint := f.crlNumber(t, f.issuer, f.key, 7, f.now.Add(-time.Hour), f.now.Add(-time.Minute), 42)
	valid := f.crlNumber(t, f.issuer, f.key, 8, f.now.Add(-time.Minute), f.now.Add(time.Hour), 42)
	older := f.crlNumber(t, f.issuer, f.key, 6, f.now.Add(-time.Minute), f.now.Add(time.Hour), 42)
	removed := f.crlNumber(t, f.issuer, f.key, 8, f.now.Add(-time.Minute), f.now.Add(time.Hour))
	equivocation := f.crlNumber(t, f.issuer, f.key, 7, f.now.Add(-time.Minute), f.now.Add(time.Hour), 42)
	backdated := f.crlNumber(t, f.issuer, f.key, 8, f.now.Add(-2*time.Hour), f.now.Add(time.Hour), 42)
	futureCheckpoint := f.crlNumber(t, f.issuer, f.key, 7, f.now.Add(time.Minute), f.now.Add(time.Hour), 42)
	tampered := append([]byte(nil), checkpoint...)
	tampered[len(tampered)-1] ^= 1
	for _, tc := range []struct {
		name       string
		candidate  []byte
		checkpoint [][]byte
	}{
		{"missing-checkpoint", valid, nil},
		{"malformed-checkpoint", valid, [][]byte{[]byte("not DER")}},
		{"bad-signature", valid, [][]byte{tampered}},
		{"future-checkpoint", valid, [][]byte{futureCheckpoint}},
		{"number-rollback", older, [][]byte{checkpoint}},
		{"revocation-removed", removed, [][]byte{checkpoint}},
		{"same-number-different-bytes", equivocation, [][]byte{checkpoint}},
		{"this-update-rollback", backdated, [][]byte{checkpoint}},
		{"expired-live-bundle", checkpoint, [][]byte{checkpoint}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := NewHostCredentialRevocationListStoreFromCheckpoint(
				[][]byte{tc.candidate}, tc.checkpoint, issuers, f.now,
			)
			if err != ErrHostCredential || store != nil {
				t.Fatalf("unsafe restart accepted: store=%v err=%v", store, err)
			}
		})
	}
	store, err := NewHostCredentialRevocationListStoreFromCheckpoint(
		[][]byte{valid}, [][]byte{checkpoint}, issuers, f.now,
	)
	if err != nil || store == nil {
		t.Fatalf("valid advance from expired checkpoint rejected: %v", err)
	}
	if err := store.ValidateCurrent(f.now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.VerifyHostCredential([][]byte{f.leafDER}, f.roots, "ccp.example", f.now); err == nil {
		t.Fatal("restart restored a revoked host")
	}
	// Exact current checkpoint replay is permitted and leaves revocation intact.
	replayed, err := NewHostCredentialRevocationListStoreFromCheckpoint(
		[][]byte{valid}, [][]byte{valid}, issuers, f.now,
	)
	if err != nil || replayed == nil {
		t.Fatalf("exact checkpoint replay rejected: %v", err)
	}
	if _, err := replayed.VerifyHostCredential([][]byte{f.leafDER}, f.roots, "ccp.example", f.now); err == nil {
		t.Fatal("exact checkpoint replay restored revoked host")
	}
}

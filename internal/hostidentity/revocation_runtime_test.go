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

func TestHostRevocationRuntimeRefresh(t *testing.T) {
	f := newHostCredentialRevocationFixture(t)
	issuers := []*x509.Certificate{f.issuer}
	build := func(revision, number int64, serials ...int64) HostRevocationCheckpoint {
		t.Helper()
		raw := f.crlNumber(t, f.issuer, f.key, number, f.now.Add(-time.Minute), f.now.Add(time.Hour), serials...)
		value, err := BuildHostRevocationCheckpoint(revision, [][]byte{raw}, issuers, f.now)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	first := build(1, 1, 99)
	latest := build(2, 2, 99, 42)
	conflict := build(2, 3, 99, 42)
	removed := build(3, 3, 42)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	primary := &checkpointAuthorityFixture{value: first}
	anchor := first.Anchor
	unavailable := false
	clock := f.now
	source := signedAnchorSourceFunc(func(_ context.Context, scope string, nonce [32]byte) (HostRevocationAnchorProof, error) {
		if unavailable {
			return HostRevocationAnchorProof{}, errors.New("unavailable")
		}
		return SignHostRevocationAnchorProof(key, scope, nonce, anchor)
	})
	runtime, err := NewHostRevocationRuntime(primary, source, pub, "runtime-test", issuers, time.Minute, func() time.Time { return clock })
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	chain := [][]byte{f.leafDER}
	assertDenied := func() {
		t.Helper()
		subject, got, err := runtime.VerifyHostCredential(chain, f.roots, "ccp.example")
		if err == nil || subject != "" || got != (HostRevocationCheckpointAnchor{}) {
			t.Fatal("unavailable or revoked credential accepted")
		}
	}
	assertDenied()
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if subject, got, err := runtime.VerifyHostCredential(chain, f.roots, "ccp.example"); err != nil || subject == "" || got != first.Anchor {
		t.Fatalf("valid initial credential denied: %v", err)
	}
	clock = f.now.Add(time.Minute)
	assertDenied()
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	anchor = latest.Anchor
	if err := runtime.Refresh(ctx); err == nil {
		t.Fatal("stale primary accepted")
	}
	assertDenied()
	primary.value = latest
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	assertDenied()
	for _, bad := range []HostRevocationCheckpoint{first, conflict, removed} {
		primary.value = bad
		anchor = bad.Anchor
		if err := runtime.Refresh(ctx); err == nil {
			t.Fatal("rollback, conflicting revision or removed revocation accepted")
		}
		assertDenied()
	}
	primary.value = latest
	anchor = latest.Anchor
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	unavailable = true
	if err := runtime.Refresh(ctx); err == nil {
		t.Fatal("unavailable authority accepted")
	}
	assertDenied()
	if primary.writes != 0 {
		t.Fatal("read-only runtime changed checkpoint")
	}
}

func TestHostRevocationRuntimeRefreshFencesPendingAndChangedAnchor(t *testing.T) {
	f := newHostCredentialRevocationFixture(t)
	issuers := []*x509.Certificate{f.issuer}
	build := func(revision int64, serials ...int64) HostRevocationCheckpoint {
		t.Helper()
		raw := f.crlNumber(t, f.issuer, f.key, revision, f.now.Add(-time.Minute), f.now.Add(time.Hour), serials...)
		value, err := BuildHostRevocationCheckpoint(revision, [][]byte{raw}, issuers, f.now)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	first := build(1)
	latest := build(2, 42)
	primary := &checkpointAuthorityFixture{value: first}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	calls := 0
	source := signedAnchorSourceFunc(func(ctx context.Context, scope string, nonce [32]byte) (HostRevocationAnchorProof, error) {
		calls++
		anchor := first.Anchor
		if calls == 3 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return HostRevocationAnchorProof{}, ctx.Err()
			}
		}
		if calls >= 4 {
			anchor = latest.Anchor
		}
		return SignHostRevocationAnchorProof(key, scope, nonce, anchor)
	})
	runtime, err := NewHostRevocationRuntime(primary, source, pub, "runtime-test", issuers, time.Minute, func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- runtime.Refresh(ctx) }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("refresh did not enter authority")
	}
	if subject, _, err := runtime.VerifyHostCredential([][]byte{f.leafDER}, f.roots, "ccp.example"); err == nil || subject != "" {
		close(release)
		t.Fatal("request authorized during pending refresh")
	}
	close(release)
	if err := <-done; err == nil {
		t.Fatal("changed signed anchor accepted")
	}
	if subject, _, err := runtime.VerifyHostCredential([][]byte{f.leafDER}, f.roots, "ccp.example"); err == nil || subject != "" {
		t.Fatal("request authorized after inconsistent refresh")
	}
}

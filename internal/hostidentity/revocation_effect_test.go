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

func TestHostRevocationRuntimeEffectFence(t *testing.T) {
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
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	primary := &checkpointAuthorityFixture{value: first}
	anchor := first.Anchor
	source := signedAnchorSourceFunc(func(_ context.Context, scope string, nonce [32]byte) (HostRevocationAnchorProof, error) {
		return SignHostRevocationAnchorProof(key, scope, nonce, anchor)
	})
	clock := f.now
	runtime, err := NewHostRevocationRuntime(primary, source, pub, "effect-test", issuers, time.Minute, func() time.Time { return clock })
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	chain := [][]byte{f.leafDER}
	effects := 0
	effect := func(ctx context.Context, subject string, observed HostRevocationCheckpointAnchor) error {
		effects++
		if subject == "" || observed != first.Anchor {
			t.Fatal("effect received wrong verified identity")
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("effect context has no freshness bound")
		}
		return nil
	}
	run := func(ctx context.Context, expected HostRevocationCheckpointAnchor) error {
		return runtime.ExecuteHostCredentialEffect(ctx, expected, chain, f.roots, "ccp.example", effect)
	}
	if err := run(ctx, first.Anchor); err == nil || effects != 0 {
		t.Fatal("uninitialized runtime executed effect")
	}
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, HostRevocationCheckpointAnchor{}); err == nil || effects != 0 {
		t.Fatal("missing expected anchor executed effect")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := run(cancelled, first.Anchor); err == nil || effects != 0 {
		t.Fatal("cancelled request executed effect")
	}
	if err := run(ctx, first.Anchor); err != nil || effects != 1 {
		t.Fatalf("valid request did not execute exactly once: %v", err)
	}
	sentinel := errors.New("repository outcome")
	err = runtime.ExecuteHostCredentialEffect(ctx, first.Anchor, chain, f.roots, "ccp.example",
		func(context.Context, string, HostRevocationCheckpointAnchor) error { return sentinel })
	if !errors.Is(err, sentinel) {
		t.Fatal("repository result was replaced")
	}
	clock = f.now.Add(time.Minute)
	if err := run(ctx, first.Anchor); err == nil || effects != 1 {
		t.Fatal("expired freshness budget executed effect")
	}
	anchor = latest.Anchor
	primary.value = latest
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, first.Anchor); err == nil || effects != 1 {
		t.Fatal("old request anchor executed after refresh")
	}
	if err := run(ctx, latest.Anchor); err == nil || effects != 1 {
		t.Fatal("revoked certificate executed effect")
	}
}

func TestHostRevocationRuntimeEffectFenceConcurrent(t *testing.T) {
	f := newHostCredentialRevocationFixture(t)
	issuers := []*x509.Certificate{f.issuer}
	raw := f.crlNumber(t, f.issuer, f.key, 1, f.now.Add(-time.Minute), f.now.Add(time.Hour))
	first, err := BuildHostRevocationCheckpoint(1, [][]byte{raw}, issuers, f.now)
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	primary := &checkpointAuthorityFixture{value: first}
	refreshEntered := make(chan struct{})
	releaseRefresh := make(chan struct{})
	calls := 0
	source := signedAnchorSourceFunc(func(ctx context.Context, scope string, nonce [32]byte) (HostRevocationAnchorProof, error) {
		calls++
		if calls == 3 {
			close(refreshEntered)
			select {
			case <-releaseRefresh:
			case <-ctx.Done():
				return HostRevocationAnchorProof{}, ctx.Err()
			}
		}
		return SignHostRevocationAnchorProof(key, scope, nonce, first.Anchor)
	})
	runtime, err := NewHostRevocationRuntime(primary, source, pub, "effect-test", issuers, time.Minute, func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	chain := [][]byte{f.leafDER}
	run := func(effect func(context.Context, string, HostRevocationCheckpointAnchor) error) error {
		return runtime.ExecuteHostCredentialEffect(ctx, first.Anchor, chain, f.roots, "ccp.example", effect)
	}
	effectEntered := make(chan struct{})
	releaseEffect := make(chan struct{})
	effectDone := make(chan error, 1)
	go func() {
		effectDone <- run(func(ctx context.Context, _ string, _ HostRevocationCheckpointAnchor) error {
			close(effectEntered)
			select {
			case <-releaseEffect:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case <-effectEntered:
	case <-ctx.Done():
		t.Fatal("effect not admitted")
	}
	deny := func(context.Context, string, HostRevocationCheckpointAnchor) error {
		t.Error("competing effect executed")
		return nil
	}
	if err := run(deny); err == nil {
		close(releaseEffect)
		t.Fatal("competing effect admitted")
	}
	refreshDone := make(chan error, 1)
	go func() { refreshDone <- runtime.Refresh(ctx) }()
	select {
	case <-refreshEntered:
		close(releaseEffect)
		t.Fatal("refresh entered authority while effect active")
	default:
	}
	close(releaseEffect)
	if err := <-effectDone; err != nil {
		t.Fatal(err)
	}
	select {
	case <-refreshEntered:
	case <-ctx.Done():
		t.Fatal("refresh did not enter after effect")
	}
	if err := run(deny); err == nil {
		close(releaseRefresh)
		t.Fatal("effect admitted during refresh")
	}
	close(releaseRefresh)
	if err := <-refreshDone; err != nil {
		t.Fatal(err)
	}
	if err := run(func(context.Context, string, HostRevocationCheckpointAnchor) error { return nil }); err != nil {
		t.Fatalf("effect gate not reopened: %v", err)
	}
}

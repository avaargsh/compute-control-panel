package hostidentity

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func newRevocationLifecycleFixture(t *testing.T) (*HostRevocationRuntime, HostRevocationCheckpointAnchor, [][]byte, *x509.CertPool, *atomic.Bool) {
	t.Helper()
	f := newHostCredentialRevocationFixture(t)
	issuers := []*x509.Certificate{f.issuer}
	raw := f.crlNumber(t, f.issuer, f.key, 1, f.now.Add(-time.Minute), f.now.Add(time.Hour))
	checkpoint, err := BuildHostRevocationCheckpoint(1, [][]byte{raw}, issuers, f.now)
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var unavailable atomic.Bool
	source := signedAnchorSourceFunc(func(_ context.Context, scope string, nonce [32]byte) (HostRevocationAnchorProof, error) {
		if unavailable.Load() {
			return HostRevocationAnchorProof{}, errors.New("fixture unavailable")
		}
		return SignHostRevocationAnchorProof(key, scope, nonce, checkpoint.Anchor)
	})
	r, err := NewHostRevocationRuntime(&checkpointAuthorityFixture{value: checkpoint}, source, pub, "lifecycle-test", issuers, time.Minute, func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	return r, checkpoint.Anchor, [][]byte{f.leafDER}, f.roots, &unavailable
}

func TestHostRevocationRuntimeLifecycleScheduler(t *testing.T) {
	r, _, _, _, unavailable := newRevocationLifecycleFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if r.Ready() || r.Running() {
		t.Fatal("uninitialized runtime reported ready or running")
	}
	if err := r.Run(ctx, time.Minute, time.Second); err == nil {
		t.Fatal("unsafe refresh interval accepted")
	}
	ticks := make(chan time.Time)
	results := make(chan error)
	done := make(chan error, 1)
	go func() {
		done <- r.runRefreshLoop(ctx, time.Second, time.Second, ticks, results)
	}()
	await := func(wantReady bool) {
		t.Helper()
		select {
		case err := <-results:
			if (err == nil) != wantReady || r.Ready() != wantReady || !r.Running() {
				t.Fatalf("unexpected refresh state ready=%t running=%t err=%v", r.Ready(), r.Running(), err)
			}
		case <-ctx.Done():
			t.Fatal("refresh loop did not produce result")
		}
	}
	tick := func() {
		t.Helper()
		select {
		case ticks <- time.Now():
		case <-ctx.Done():
			t.Fatal("refresh loop did not accept tick")
		}
	}
	await(true)
	if err := r.Run(ctx, time.Second, time.Second); err == nil {
		t.Fatal("second scheduler accepted")
	}
	unavailable.Store(true)
	tick()
	await(false)
	unavailable.Store(false)
	tick()
	await(true)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("scheduler failed to stop")
	}
	if r.Ready() || r.Running() {
		t.Fatal("stopped runtime reported ready or running")
	}
	if err := r.Refresh(context.Background()); err == nil {
		t.Fatal("stopped runtime reopened")
	}
}

func TestHostRevocationRuntimeLifecycleCloseCancelsEffect(t *testing.T) {
	r, anchor, chain, roots, _ := newRevocationLifecycleFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	done := make(chan error, 1)
	outcome := errors.New("repository outcome after cancellation")
	go func() {
		done <- r.ExecuteHostCredentialEffect(ctx, anchor, chain, roots, "ccp.example",
			func(effectCtx context.Context, _ string, _ HostRevocationCheckpointAnchor) error {
				close(entered)
				<-effectCtx.Done()
				return outcome
			})
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("effect did not start")
	}
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, outcome) {
		t.Fatalf("repository outcome lost: %v", err)
	}
	if r.Ready() || r.Refresh(ctx) == nil {
		t.Fatal("closed runtime reopened")
	}
	if err := r.Close(ctx); err != nil {
		t.Fatal("idempotent close failed")
	}
	if err := r.ExecuteHostCredentialEffect(ctx, anchor, chain, roots, "ccp.example",
		func(context.Context, string, HostRevocationCheckpointAnchor) error {
			t.Error("closed runtime executed effect")
			return nil
		}); err == nil {
		t.Fatal("closed runtime accepted effect")
	}
}

func TestHostRevocationRuntimeLifecycleRefreshLockCancellation(t *testing.T) {
	r, anchor, chain, roots, _ := newRevocationLifecycleFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	done := make(chan error, 1)
	go func() {
		done <- r.ExecuteHostCredentialEffect(ctx, anchor, chain, roots, "ccp.example",
			func(effectCtx context.Context, _ string, _ HostRevocationCheckpointAnchor) error {
				close(entered)
				select {
				case <-release:
					return nil
				case <-effectCtx.Done():
					return effectCtx.Err()
				}
			})
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("effect did not start")
	}
	attempt, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stop()
	refreshDone := make(chan error, 1)
	go func() { refreshDone <- r.Refresh(attempt) }()
	select {
	case err := <-refreshDone:
		if err == nil || r.Ready() {
			t.Fatal("timed-out refresh authorized stale state")
		}
	case <-time.After(time.Second):
		t.Fatal("refresh ignored lock-wait cancellation")
	}
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	<-done
	if r.Ready() {
		t.Fatal("closed runtime became ready")
	}
}

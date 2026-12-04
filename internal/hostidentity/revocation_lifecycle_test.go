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

func TestHostRevocationRuntimeLifecycleScheduleBudget(t *testing.T) {
	r, _, _, _, _ := newRevocationLifecycleFixture(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		interval time.Duration
		attempt  time.Duration
		want     bool
	}{
		{name: "inside freshness budget", interval: 20 * time.Second, attempt: 39 * time.Second, want: true},
		{name: "exact freshness boundary", interval: 20 * time.Second, attempt: 40 * time.Second, want: false},
		{name: "outside freshness budget", interval: 20 * time.Second, attempt: 41 * time.Second, want: false},
		{name: "interval consumes freshness budget", interval: time.Minute, attempt: time.Second, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := r.validSchedule(ctx, tc.interval, tc.attempt); got != tc.want {
				t.Fatalf("validSchedule(%s, %s) = %t, want %t", tc.interval, tc.attempt, got, tc.want)
			}
		})
	}
}

func TestHostRevocationRuntimeLifecycleReadinessTracksCRLExpiry(t *testing.T) {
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
	var clock = f.now
	source := signedAnchorSourceFunc(func(_ context.Context, scope string, nonce [32]byte) (HostRevocationAnchorProof, error) {
		return SignHostRevocationAnchorProof(key, scope, nonce, checkpoint.Anchor)
	})
	r, err := NewHostRevocationRuntime(&checkpointAuthorityFixture{value: checkpoint}, source, pub,
		"lifecycle-expiry-test", issuers, 2*time.Hour, func() time.Time { return clock })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if !r.Ready() {
		t.Fatal("fresh checkpoint was not ready")
	}
	clock = f.now.Add(time.Hour + time.Second)
	if r.Ready() {
		t.Fatal("expired CRL remained ready inside the larger local max-age budget")
	}
	if subject, _, err := r.VerifyHostCredential([][]byte{f.leafDER}, f.roots, "ccp.example"); err == nil || subject != "" {
		t.Fatal("credential accepted after CRL expiry")
	}
}

func TestHostRevocationRuntimeLifecycleCloseReportsUnconfirmedDrain(t *testing.T) {
	r, anchor, chain, roots, _ := newRevocationLifecycleFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var released atomic.Bool
	releaseEffect := func() {
		if released.CompareAndSwap(false, true) {
			close(release)
		}
	}
	defer releaseEffect()
	outcome := errors.New("durable effect outcome after cancellation")
	done := make(chan error, 1)
	go func() {
		done <- r.ExecuteHostCredentialEffect(ctx, anchor, chain, roots, "ccp.example",
			func(_ context.Context, _ string, _ HostRevocationCheckpointAnchor) error {
				close(entered)
				<-release // Deliberately model a non-cooperative dependency.
				return outcome
			})
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("effect did not start")
	}
	drainCtx, drainCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	drainErr := r.Close(drainCtx)
	drainCancel()
	if !errors.Is(drainErr, context.DeadlineExceeded) {
		releaseEffect()
		<-done
		t.Fatalf("Close reported an unconfirmed drain as %v, want deadline exceeded", drainErr)
	}
	if r.Ready() {
		releaseEffect()
		<-done
		t.Fatal("runtime remained ready after bounded drain expired")
	}
	releaseEffect()
	if err := <-done; !errors.Is(err, outcome) {
		t.Fatalf("callback outcome was not preserved: %v", err)
	}
	if err := r.Close(ctx); err != nil {
		t.Fatalf("Close did not confirm drain after callback returned: %v", err)
	}
	if r.Ready() || r.Refresh(ctx) == nil {
		t.Fatal("runtime reopened after drain")
	}
}

func TestHostRevocationRuntimeLifecycleCloseCancelsAuthorityRead(t *testing.T) {
	r, _, _, _, _ := newRevocationLifecycleFixture(t)
	entered := make(chan struct{})
	var enteredOnce atomic.Bool
	r.source = signedAnchorSourceFunc(func(ctx context.Context, _ string, _ [32]byte) (HostRevocationAnchorProof, error) {
		if enteredOnce.CompareAndSwap(false, true) {
			close(entered)
		}
		<-ctx.Done()
		return HostRevocationAnchorProof{}, ctx.Err()
	})
	refreshDone := make(chan error, 1)
	go func() { refreshDone <- r.Refresh(context.Background()) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not enter the signed authority read")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.Close(ctx); err != nil {
		t.Fatalf("Close failed to cancel and drain authority read: %v", err)
	}
	if err := <-refreshDone; err == nil {
		t.Fatal("authority read succeeded after runtime shutdown")
	}
	if r.Ready() || r.Refresh(context.Background()) == nil {
		t.Fatal("authority-read cancellation republished a stopped runtime")
	}
}


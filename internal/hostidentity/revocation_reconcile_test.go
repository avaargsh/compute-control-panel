package hostidentity

import (
	"context"
	"crypto/x509"
	"testing"
	"time"
)

func TestHostRevocationCheckpointReconcile(t *testing.T) {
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
	before := build(1, 1, 42)
	latest := build(2, 2, 42, 99)
	conflicting := build(2, 3, 42, 99)
	removed := build(2, 2, 99)
	ahead := build(3, 3, 42, 99)
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		primary HostRevocationCheckpoint
		anchor  HostRevocationCheckpoint
		fail    bool
		refuse  bool
	}{
		{"missing-primary", HostRevocationCheckpoint{}, latest, false, false},
		{"missing-anchor", before, HostRevocationCheckpoint{}, false, false},
		{"same-revision-conflict", conflicting, latest, false, false},
		{"primary-ahead", ahead, latest, false, false},
		{"gap", before, ahead, false, false},
		{"revocation-removed", before, removed, false, false},
		{"ambiguous-commit", before, latest, true, false},
		{"cas-conflict", before, latest, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &checkpointAuthorityFixture{value: tc.primary, fail: tc.fail, refuse: tc.refuse}
			a := &checkpointAuthorityFixture{value: tc.anchor}
			got, err := ReconcileHostRevocationCheckpoint(ctx, p, a, tc.anchor.Anchor, issuers, f.now)
			if err == nil || got != (HostRevocationCheckpointAnchor{}) || p.writes != 0 || a.writes != 0 || p.value.Anchor != tc.primary.Anchor {
				t.Fatalf("unsafe reconciliation: %+v err=%v writes=%d", got, err, p.writes)
			}
		})
	}
	p := &checkpointAuthorityFixture{value: before}
	a := &checkpointAuthorityFixture{value: latest}
	got, err := ReconcileHostRevocationCheckpoint(ctx, p, a, latest.Anchor, issuers, f.now)
	if err != nil || got != latest.Anchor || p.value.Anchor != latest.Anchor || p.writes != 1 || a.writes != 0 {
		t.Fatalf("recovery failed: %+v err=%v", got, err)
	}
	got, err = ReconcileHostRevocationCheckpoint(ctx, p, a, latest.Anchor, issuers, f.now)
	if err != nil || got != latest.Anchor || p.writes != 1 {
		t.Fatal("replay changed committed state")
	}
	if got, err := ReconcileHostRevocationCheckpoint(ctx, p, a, before.Anchor, issuers, f.now); err == nil || got != (HostRevocationCheckpointAnchor{}) {
		t.Fatal("stale expected anchor accepted")
	}
	if got, err := ReconcileHostRevocationCheckpoint(ctx, p, a, latest.Anchor, issuers, f.now.Add(time.Hour)); err == nil || got != (HostRevocationCheckpointAnchor{}) {
		t.Fatal("expired anchor accepted")
	}
}

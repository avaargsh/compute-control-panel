package hostidentity

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"sync"
	"testing"
	"time"
)

// In-memory test authority models atomic CAS, not durable storage.
type checkpointAuthorityFixture struct {
	mu     sync.Mutex
	value  HostRevocationCheckpoint
	fail   bool
	refuse bool
	writes int
}

func (a *checkpointAuthorityFixture) Load(_ context.Context) (HostRevocationCheckpoint, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.value, nil
}

func (a *checkpointAuthorityFixture) CompareAndSwap(_ context.Context, expected HostRevocationCheckpointAnchor, next HostRevocationCheckpoint) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fail {
		return false, errors.New("unconfirmed commit")
	}
	if a.refuse || a.value.Anchor != expected {
		return false, nil
	}
	a.value = next
	a.writes++
	return true, nil
}

func TestHostRevocationCheckpointCASPublication(t *testing.T) {
	f := newHostCredentialRevocationFixture(t)
	issuers := []*x509.Certificate{f.issuer}
	ctx := context.Background()
	initial := f.crlNumber(t, f.issuer, f.key, 1, f.now.Add(-time.Minute), f.now.Add(time.Hour), 42)
	newer := f.crlNumber(t, f.issuer, f.key, 2, f.now.Add(-time.Minute), f.now.Add(time.Hour), 42, 99)
	first, err := BuildHostRevocationCheckpoint(1, [][]byte{initial}, issuers, f.now)
	if err != nil {
		t.Fatal(err)
	}
	a := &checkpointAuthorityFixture{value: first}
	next, err := PublishHostRevocationCheckpoint(ctx, a, first.Anchor, [][]byte{newer}, issuers, f.now)
	if err != nil || next.Revision != 2 || next.Digest == first.Anchor.Digest || a.writes != 1 {
		t.Fatalf("confirmed publication: anchor=%+v writes=%d err=%v", next, a.writes, err)
	}
	committed, err := a.Load(ctx)
	if err != nil || committed.Anchor != next {
		t.Fatalf("published anchor not retained: %v", err)
	}
	store, err := NewHostCredentialRevocationListStoreFromCheckpoint(committed.DER, first.DER, issuers, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.VerifyHostCredential([][]byte{f.leafDER}, f.roots, "ccp.example", f.now); err == nil {
		t.Fatal("publication lost the previous revoked certificate")
	}
	replayed, err := PublishHostRevocationCheckpoint(ctx, a, next, [][]byte{newer}, issuers, f.now)
	if err != nil || replayed != next || a.writes != 1 {
		t.Fatalf("exact replay must not advance revision: %+v writes=%d err=%v", replayed, a.writes, err)
	}
	newer[len(newer)-1] ^= 1
	if _, err := BuildHostRevocationCheckpoint(next.Revision, committed.DER, issuers, f.now); err != nil {
		t.Fatal("caller mutation affected retained DER")
	}
}

func TestHostRevocationCheckpointCASRejectsUnsafeOrUnconfirmed(t *testing.T) {
	f := newHostCredentialRevocationFixture(t)
	ctx := context.Background()
	issuers := []*x509.Certificate{f.issuer}
	initial := f.crlNumber(t, f.issuer, f.key, 2, f.now.Add(-time.Minute), f.now.Add(time.Hour), 42)
	newer := f.crlNumber(t, f.issuer, f.key, 3, f.now.Add(-time.Minute), f.now.Add(time.Hour), 42)
	older := f.crlNumber(t, f.issuer, f.key, 1, f.now.Add(-time.Minute), f.now.Add(time.Hour), 42)
	removed := f.crlNumber(t, f.issuer, f.key, 3, f.now.Add(-time.Minute), f.now.Add(time.Hour))
	first, err := BuildHostRevocationCheckpoint(8, [][]byte{initial}, issuers, f.now)
	if err != nil {
		t.Fatal(err)
	}
	badAnchor := first.Anchor
	badAnchor.Digest[0] ^= 1
	tampered := HostRevocationCheckpoint{Anchor: first.Anchor, DER: [][]byte{newer}}
	for _, tc := range []struct {
		name     string
		expected HostRevocationCheckpointAnchor
		stored   HostRevocationCheckpoint
		next     []byte
		fail     bool
		refuse   bool
	}{
		{"wrong-anchor", badAnchor, first, newer, false, false},
		{"missing-checkpoint", first.Anchor, HostRevocationCheckpoint{}, newer, false, false},
		{"wrong-payload-digest", first.Anchor, tampered, newer, false, false},
		{"number-rollback", first.Anchor, first, older, false, false},
		{"revocation-removed", first.Anchor, first, removed, false, false},
		{"commit-unconfirmed", first.Anchor, first, newer, true, false},
		{"cas-conflict", first.Anchor, first, newer, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &checkpointAuthorityFixture{value: tc.stored, fail: tc.fail, refuse: tc.refuse}
			got, err := PublishHostRevocationCheckpoint(ctx, a, tc.expected, [][]byte{tc.next}, issuers, f.now)
			if err == nil || got != (HostRevocationCheckpointAnchor{}) || a.writes != 0 || a.value.Anchor != tc.stored.Anchor {
				t.Fatalf("unsafe or unconfirmed publication: %+v writes=%d err=%v", got, a.writes, err)
			}
		})
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	a := &checkpointAuthorityFixture{value: first}
	if got, err := PublishHostRevocationCheckpoint(cancelled, a, first.Anchor, [][]byte{newer}, issuers, f.now); err == nil || got != (HostRevocationCheckpointAnchor{}) || a.writes != 0 {
		t.Fatal("cancelled publication succeeded")
	}
}

func TestHostRevocationCheckpointCASConcurrentPublishersHaveOneWinner(t *testing.T) {
	f := newHostCredentialRevocationFixture(t)
	issuers := []*x509.Certificate{f.issuer}
	initial := f.crlNumber(t, f.issuer, f.key, 1, f.now.Add(-time.Minute), f.now.Add(time.Hour), 42)
	first, err := BuildHostRevocationCheckpoint(1, [][]byte{initial}, issuers, f.now)
	if err != nil {
		t.Fatal(err)
	}
	a := &checkpointAuthorityFixture{value: first}
	start := make(chan struct{})
	type result struct {
		anchor HostRevocationCheckpointAnchor
		err    error
	}
	results := make(chan result, 2)
	for _, number := range []int64{2, 3} {
		raw := f.crlNumber(t, f.issuer, f.key, number, f.now.Add(-time.Minute), f.now.Add(time.Hour), 42)
		go func() {
			<-start
			anchor, err := PublishHostRevocationCheckpoint(context.Background(), a, first.Anchor, [][]byte{raw}, issuers, f.now)
			results <- result{anchor, err}
		}()
	}
	close(start)
	winners := 0
	var winner HostRevocationCheckpointAnchor
	for i := 0; i < 2; i++ {
		got := <-results
		if got.err == nil {
			winners++
			winner = got.anchor
		}
	}
	committed, err := a.Load(context.Background())
	if err != nil || winners != 1 || winner.Revision != 2 || committed.Anchor != winner || a.writes != 1 {
		t.Fatalf("CAS did not select one winner: winners=%d anchor=%+v err=%v", winners, committed.Anchor, err)
	}
}

func TestHostRevocationCheckpointCanonicalIssuerOrder(t *testing.T) {
	f := newHostCredentialRevocationFixture(t)
	template := *f.issuer
	template.RawSubject = nil
	template.Subject = pkix.Name{CommonName: "second checkpoint issuer"}
	template.SubjectKeyId = []byte{5, 6, 7, 8}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, f.key.Public(), f.key)
	if err != nil {
		t.Fatal(err)
	}
	second, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	a := f.crlNumber(t, f.issuer, f.key, 1, f.now.Add(-time.Minute), f.now.Add(time.Hour), 42)
	b := f.crlNumber(t, second, f.key, 1, f.now.Add(-time.Minute), f.now.Add(time.Hour), 99)
	first, err := BuildHostRevocationCheckpoint(1, [][]byte{a, b}, []*x509.Certificate{f.issuer, second}, f.now)
	if err != nil {
		t.Fatal(err)
	}
	reordered, err := BuildHostRevocationCheckpoint(1, [][]byte{b, a}, []*x509.Certificate{second, f.issuer}, f.now)
	if err != nil || first.Anchor != reordered.Anchor {
		t.Fatalf("bundle order changed digest: %v", err)
	}
	if _, err := BuildHostRevocationCheckpoint(0, [][]byte{a, b}, []*x509.Certificate{f.issuer, second}, f.now); err == nil {
		t.Fatal("zero revision accepted")
	}
	if _, err := BuildHostRevocationCheckpoint(1, [][]byte{append(append([]byte(nil), a...), 0)}, []*x509.Certificate{f.issuer}, f.now); err == nil {
		t.Fatal("trailing bytes accepted as canonical DER")
	}
}

func TestHostRevocationCheckpointPinnedLoad(t *testing.T) {
	f := newHostCredentialRevocationFixture(t)
	issuers := []*x509.Certificate{f.issuer}
	ctx := context.Background()
	raw := f.crlNumber(t, f.issuer, f.key, 2, f.now.Add(-time.Minute), f.now.Add(time.Hour), 42)
	first, err := BuildHostRevocationCheckpoint(2, [][]byte{raw}, issuers, f.now)
	if err != nil {
		t.Fatal(err)
	}
	a := &checkpointAuthorityFixture{value: first}
	store, err := LoadHostRevocationCheckpointStore(ctx, a, first.Anchor, issuers, f.now)
	if err != nil || store == nil {
		t.Fatalf("valid pinned checkpoint rejected: %v", err)
	}
	if _, err := store.VerifyHostCredential([][]byte{f.leafDER}, f.roots, "ccp.example", f.now); err == nil {
		t.Fatal("pinned load restored a revoked certificate")
	}
	wrong := first.Anchor
	wrong.Digest[0] ^= 1
	older := first.Anchor
	older.Revision--
	for _, tc := range []struct {
		name   string
		anchor HostRevocationCheckpointAnchor
		now    time.Time
	}{
		{"missing", HostRevocationCheckpointAnchor{}, f.now},
		{"wrong-digest", wrong, f.now},
		{"stale-revision", older, f.now},
		{"expired", first.Anchor, f.now.Add(time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if store, err := LoadHostRevocationCheckpointStore(ctx, a, tc.anchor, issuers, tc.now); err == nil || store != nil {
				t.Fatal("unsafe pinned load accepted")
			}
		})
	}
	a.value.DER = [][]byte{f.crlNumber(t, f.issuer, f.key, 3, f.now.Add(-time.Minute), f.now.Add(time.Hour), 42)}
	if store, err := LoadHostRevocationCheckpointStore(ctx, a, first.Anchor, issuers, f.now); err == nil || store != nil {
		t.Fatal("changed DER with retained anchor accepted")
	}
	if a.writes != 0 {
		t.Fatal("read-only load mutated authority")
	}
}

package httpapi

import (
	"crypto/ed25519"
	"testing"
	"time"
)

func TestDRAHistoryAttestationPair(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	collectorPublic, collectorPrivate, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	providerPublic, providerPrivate, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	scope := DRAHistoryScope{"tenant-a", "provider-a", "cluster-a", "tenant-a"}
	want := [2]DRAHistoryStatement{
		{Scope: scope, Role: DRAHistoryCollector, SourceID: "collector-a", KeyID: "key-a", ContentDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", ObservedAt: now.Add(-time.Minute)},
		{Scope: scope, Role: DRAHistoryProvider, SourceID: "provider-observer-a", KeyID: "key-b", ContentDigest: "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", ObservedAt: now.Add(-time.Second)},
	}
	keys := [2]DRAHistoryKey{
		{Scope: scope, Role: want[0].Role, SourceID: want[0].SourceID, KeyID: want[0].KeyID, PublicKey: collectorPublic, ValidFrom: now.Add(-time.Hour), ValidUntil: now.Add(time.Hour)},
		{Scope: scope, Role: want[1].Role, SourceID: want[1].SourceID, KeyID: want[1].KeyID, PublicKey: providerPublic, ValidFrom: now.Add(-time.Hour), ValidUntil: now.Add(time.Hour)},
	}
	var signed [2]DRAHistoryAttestation
	for i, private := range []ed25519.PrivateKey{collectorPrivate, providerPrivate} {
		payload, err := draHistorySigningBytes(want[i])
		if err != nil {
			t.Fatal(err)
		}
		signed[i] = DRAHistoryAttestation{Statement: want[i], Signature: ed25519.Sign(private, payload)}
	}
	for _, tc := range []struct {
		name string
		edit func(*[2]DRAHistoryStatement, *[2]DRAHistoryAttestation, *[2]DRAHistoryKey, *time.Time)
	}{
		{"exact", nil},
		{"tampered content", func(w *[2]DRAHistoryStatement, _ *[2]DRAHistoryAttestation, _ *[2]DRAHistoryKey, _ *time.Time) {
			w[0].ContentDigest = w[1].ContentDigest
		}},
		{"foreign tenant", func(_ *[2]DRAHistoryStatement, _ *[2]DRAHistoryAttestation, k *[2]DRAHistoryKey, _ *time.Time) {
			k[0].Scope.TenantID = "other"
		}},
		{"revoked", func(_ *[2]DRAHistoryStatement, _ *[2]DRAHistoryAttestation, k *[2]DRAHistoryKey, _ *time.Time) {
			k[1].Revoked = true
		}},
		{"expired now", func(_ *[2]DRAHistoryStatement, _ *[2]DRAHistoryAttestation, _ *[2]DRAHistoryKey, n *time.Time) {
			*n = n.Add(2 * time.Hour)
		}},
		{"before key validity", func(_ *[2]DRAHistoryStatement, _ *[2]DRAHistoryAttestation, k *[2]DRAHistoryKey, _ *time.Time) {
			k[0].ValidFrom = now
		}},
		{"role splice", func(_ *[2]DRAHistoryStatement, s *[2]DRAHistoryAttestation, _ *[2]DRAHistoryKey, _ *time.Time) {
			s[0] = s[1]
		}},
		{"same signing key", func(_ *[2]DRAHistoryStatement, s *[2]DRAHistoryAttestation, k *[2]DRAHistoryKey, _ *time.Time) {
			k[1].PublicKey = k[0].PublicKey
			payload, err := draHistorySigningBytes(s[1].Statement)
			if err != nil {
				t.Fatal(err)
			}
			s[1].Signature = ed25519.Sign(collectorPrivate, payload)
		}},
		{"zero database time", func(_ *[2]DRAHistoryStatement, _ *[2]DRAHistoryAttestation, _ *[2]DRAHistoryKey, n *time.Time) {
			*n = time.Time{}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, s, k, n := want, signed, keys, now
			if tc.edit != nil {
				tc.edit(&w, &s, &k, &n)
			}
			err := verifyDRAHistoryAttestationPair(w, s, k, n)
			if (err == nil) != (tc.edit == nil) {
				t.Fatalf("unexpected verification result: %v", err)
			}
		})
	}
}

package httpapi

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/provider"
)

const (
	DRAHistoryCollector = "COLLECTOR"
	DRAHistoryProvider  = "PROVIDER_OBSERVER"
)

// DRAHistoryScope must be derived from the trusted route, never from the
// receipt or from an attestation's self-asserted scope.
type DRAHistoryScope struct {
	TenantID   string
	ProviderID string
	ClusterID  string
	Namespace  string
}

type DRAHistoryStatement struct {
	Scope         DRAHistoryScope
	Role          string
	SourceID      string
	KeyID         string
	ContentDigest string
	ObservedAt    time.Time
}

type DRAHistoryAttestation struct {
	Statement DRAHistoryStatement
	Signature []byte
}

// DRAHistoryKey is a resolved authorization record, not a key supplied by the
// signer. The caller must load it from an independent trusted registry with
// current revocation status and an authoritative database clock.
type DRAHistoryKey struct {
	Scope      DRAHistoryScope
	Role       string
	SourceID   string
	KeyID      string
	PublicKey  ed25519.PublicKey
	ValidFrom  time.Time
	ValidUntil time.Time
	Revoked    bool
}

func draHistorySigningBytes(s DRAHistoryStatement) ([]byte, error) {
	if !validProviderManageLabel(s.Scope.TenantID) || !validDRAReceiptProviderID(s.Scope.ProviderID) ||
		!validProviderManageID(s.Scope.ClusterID) || !validProviderManageLabel(s.Scope.Namespace) ||
		(s.Role != DRAHistoryCollector && s.Role != DRAHistoryProvider) ||
		!validProviderManageID(s.SourceID) || !validProviderManageID(s.KeyID) ||
		s.ObservedAt.IsZero() || !strings.HasPrefix(s.ContentDigest, "sha256:") ||
		len(s.ContentDigest) != 71 || strings.ToLower(s.ContentDigest) != s.ContentDigest {
		return nil, provider.ErrDRAReceiptSourceUntrusted
	}
	if _, err := hex.DecodeString(s.ContentDigest[7:]); err != nil {
		return nil, provider.ErrDRAReceiptSourceUntrusted
	}
	s.ObservedAt = s.ObservedAt.UTC()
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	return append([]byte("CCP:DRA:HistoricalEvidence:v1\n"), raw...), nil
}

// verifyDRAHistoryAttestationPair is only the cryptographic preflight. The
// expected statements must be reconstructed from independently loaded facts,
// not from the signed statements. The key records and databaseNow must come
// from the trusted registry. A later write boundary must recheck current
// authorization; this helper cannot establish registry or collector trust.
func verifyDRAHistoryAttestationPair(expected [2]DRAHistoryStatement, signed [2]DRAHistoryAttestation, keys [2]DRAHistoryKey, databaseNow time.Time) error {
	reject := provider.ErrDRAReceiptSourceUntrusted
	if databaseNow.IsZero() || expected[0].Role != DRAHistoryCollector ||
		expected[1].Role != DRAHistoryProvider || expected[0].Scope != expected[1].Scope ||
		expected[0].SourceID == expected[1].SourceID || bytes.Equal(keys[0].PublicKey, keys[1].PublicKey) {
		return reject
	}
	for i, want := range expected {
		key, got := keys[i], signed[i]
		if key.Revoked || key.Scope != want.Scope || key.Role != want.Role ||
			key.SourceID != want.SourceID || key.KeyID != want.KeyID ||
			len(key.PublicKey) != ed25519.PublicKeySize || len(got.Signature) != ed25519.SignatureSize ||
			key.ValidFrom.IsZero() || !key.ValidUntil.After(key.ValidFrom) ||
			want.ObservedAt.Before(key.ValidFrom) || !want.ObservedAt.Before(key.ValidUntil) ||
			want.ObservedAt.After(databaseNow) || databaseNow.Before(key.ValidFrom) ||
			!databaseNow.Before(key.ValidUntil) {
			return reject
		}
		wantBytes, err := draHistorySigningBytes(want)
		if err != nil {
			return reject
		}
		gotBytes, err := draHistorySigningBytes(got.Statement)
		if err != nil || !bytes.Equal(wantBytes, gotBytes) ||
			!ed25519.Verify(key.PublicKey, wantBytes, got.Signature) {
			return reject
		}
	}
	return nil
}

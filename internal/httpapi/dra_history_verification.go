package httpapi

import (
	"context"
	"database/sql"

	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// DRAHistorySourceIdentity selects a key from an independently authorized
// source policy. A receipt or signed statement cannot choose its own policy.
type DRAHistorySourceIdentity struct {
	SourceID string
	KeyID    string
}

// verifyDRAHistoryRecords composes canonical evidence, scoped registry
// lookup and cryptographic verification. Its caller must independently
// load the historical facts and signatures, and choose the source identities.
// This preflight neither validates release semantics nor locks revocation
// through a journal write. It must not be used as a release commit permit.
func verifyDRAHistoryRecords(ctx context.Context, tx *sql.Tx, scope DRAHistoryScope, identities [2]DRAHistorySourceIdentity, pin provider.KueuePreDeleteDRASnapshot, queue provider.KueueQueueBindingEvidence, ops postgres.HistoricalReleaseOperations, signed [2]DRAHistoryAttestation) error {
	if ctx == nil || tx == nil || pin.TenantID != scope.TenantID ||
		pin.ProviderID != scope.ProviderID || pin.Namespace != scope.Namespace {
		return provider.ErrDRAReceiptSourceUntrusted
	}
	digests, err := draHistoryContentDigests(scope, pin, queue, ops)
	if err != nil {
		return err
	}
	expected := [2]DRAHistoryStatement{
		{Scope: scope, Role: DRAHistoryCollector, SourceID: identities[0].SourceID, KeyID: identities[0].KeyID, ContentDigest: digests[0], ObservedAt: pin.ObservedAt},
		{Scope: scope, Role: DRAHistoryProvider, SourceID: identities[1].SourceID, KeyID: identities[1].KeyID, ContentDigest: digests[1], ObservedAt: ops.Absence.Observation.ObservedAt},
	}
	for _, statement := range expected {
		if _, err := draHistorySigningBytes(statement); err != nil {
			return err
		}
	}
	keys, now, err := readDRAHistoryKeys(ctx, tx, expected)
	if err != nil {
		return err
	}
	return verifyDRAHistoryAttestationPair(expected, signed, keys, now)
}

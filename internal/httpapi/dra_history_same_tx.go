package httpapi

import (
	"context"
	"database/sql"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// verifyDRAHistoryRecordsSameTx is an unmounted transaction-owned preflight.
// The trusted caller independently loads history and selects source identities.
// It does not authorize release or mutate state. The SELECT-only history
// reader deliberately lacks permission to acquire these row locks.
func verifyDRAHistoryRecordsSameTx(ctx context.Context, tx *sql.Tx, scope DRAHistoryScope, ids [2]DRAHistorySourceIdentity, pin provider.KueuePreDeleteDRASnapshot, queue provider.KueueQueueBindingEvidence, ops postgres.HistoricalReleaseOperations, signed [2]DRAHistoryAttestation) error {
	reject := provider.ErrDRAReceiptSourceUntrusted
	if ctx == nil || tx == nil || pin.TenantID != scope.TenantID ||
		pin.ProviderID != scope.ProviderID || pin.Namespace != scope.Namespace ||
		!validProviderManageLabel(scope.TenantID) || !validDRAReceiptProviderID(scope.ProviderID) ||
		!validProviderManageID(scope.ClusterID) || !validProviderManageLabel(scope.Namespace) ||
		ids[0].SourceID == ids[1].SourceID {
		return reject
	}
	for _, id := range ids {
		if !validProviderManageID(id.SourceID) || !validProviderManageID(id.KeyID) {
			return reject
		}
	}
	// Deterministic role order; revocation INSERT takes FK KEY SHARE on
	// these same immutable rows. Fixed snapshots cannot observe a
	// revocation that committed while this lock statement was waiting.
	rows, err := tx.QueryContext(ctx, `
		WITH requested(i, role, source_id, key_id) AS (
			VALUES (0,$5::text,$6::text,$7::text),
			       (1,$8::text,$9::text,$10::text)
		)
		SELECT r.i
		FROM requested r
		JOIN public.dra_history_source_keys k
		  ON k.tenant_id=$1 AND k.provider_id=$2 AND k.cluster_id=$3 AND k.namespace=$4
		  AND k.source_role=r.role AND k.source_id=r.source_id AND k.key_id=r.key_id
		WHERE pg_catalog.current_setting('transaction_isolation')='read committed'
		ORDER BY r.i
		FOR UPDATE OF k
	`, scope.TenantID, scope.ProviderID, scope.ClusterID, scope.Namespace,
		DRAHistoryCollector, ids[0].SourceID, ids[0].KeyID,
		DRAHistoryProvider, ids[1].SourceID, ids[1].KeyID)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var i int
		if err := rows.Scan(&i); err != nil {
			return err
		}
		if i != count || count >= len(ids) {
			return reject
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if count != len(ids) {
		return reject
	}
	// A fresh statement checks both revocations and the database clock
	// after acquiring both locks, held until the caller ends its tx.
	return verifyDRAHistoryRecords(ctx, tx, scope, ids, pin, queue, ops, signed)
}

// verifyStoredDRAHistoryRecordsSameTx loads both durable signatures by the
// exact historical DELETE identity rather than accepting a caller's pair.
// Scope and source identities must still originate from independent policy;
// pin, queue and ops must be independently loaded by the trusted caller.
// This is a preflight, not authorization to release or an API endpoint.
func verifyStoredDRAHistoryRecordsSameTx(ctx context.Context, tx *sql.Tx, scope DRAHistoryScope, ids [2]DRAHistorySourceIdentity, pin provider.KueuePreDeleteDRASnapshot, queue provider.KueueQueueBindingEvidence, ops postgres.HistoricalReleaseOperations) error {
	if ctx == nil || tx == nil || pin.DeleteOperationID == "" ||
		pin.DeleteOperationID != ops.Delete.ID ||
		pin.TenantID != scope.TenantID || pin.ProviderID != scope.ProviderID ||
		pin.Namespace != scope.Namespace {
		return provider.ErrDRAReceiptSourceUntrusted
	}
	signed, err := readDRAHistoryAttestations(ctx, tx, scope, pin.DeleteOperationID)
	if err != nil {
		return err
	}
	// PostgreSQL timestamptz stores microseconds, but the signed provider
	// observation can contain nanoseconds. Require its exact stored projection
	// before recovering the original instant from independently loaded facts.
	// The signature and content digest still verify the full original instant.
	for i, want := range [2]time.Time{pin.ObservedAt, ops.Absence.Observation.ObservedAt} {
		if !signed[i].Statement.ObservedAt.Equal(want.Truncate(time.Microsecond)) {
			return provider.ErrDRAReceiptSourceUntrusted
		}
		signed[i].Statement.ObservedAt = want
	}
	return verifyDRAHistoryRecordsSameTx(ctx, tx, scope, ids, pin, queue, ops, signed)
}

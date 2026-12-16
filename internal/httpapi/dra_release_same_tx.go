package httpapi

import (
	"context"
	"database/sql"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// validateDRAReleaseEvidenceSameTx composes the independently authorized
// collector, provider observer and recorded driver evidence under one caller
// transaction. The caller must supply an authenticated Kubernetes candidate,
// trusted route scope, policy-selected history identities and durable fence.
// External observations must finish before acquiring locks. This preflight
// is not mounted, is read-only and does not authorize a terminal transition.
func validateDRAReleaseEvidenceSameTx(ctx context.Context, tx *sql.Tx, scope DRAHistoryScope, ids [2]DRAHistorySourceIdentity, fence postgres.ReleaseCommitFence, verifier *provider.DRAUnprepareVerifier, candidate provider.ReleaseEvidenceCandidate, signed provider.SignedDRAUnprepare, asOf time.Time) error {
	if ctx == nil || tx == nil || candidate.PreDeleteSnapshot == nil ||
		scope.TenantID != fence.TenantID || scope.ProviderID != fence.ProviderID ||
		scope.ClusterID != signed.Event.ClusterID || scope.Namespace != signed.Event.ClaimNamespace ||
		ids[0].SourceID == signed.Event.SourceID || ids[1].SourceID == signed.Event.SourceID {
		return provider.ErrDRAReceiptSourceUntrusted
	}
	verified, err := verifier.Correlate(candidate, signed, asOf)
	if err != nil {
		return err
	}
	pin := *candidate.PreDeleteSnapshot
	ops, err := postgres.ReadFencedHistoricalReleaseOperations(ctx, tx, pin, fence)
	if err != nil {
		return err
	}
	// Never silently replace a stale or spliced previously observed operation
	// with a fresh row. Normalize timestamps only, preserving all other fields.
	create, remove, absence := candidate.Create, candidate.Delete, candidate.ProviderAbsence
	create.LeaseExpiresAt = create.LeaseExpiresAt.UTC()
	remove.LeaseExpiresAt = remove.LeaseExpiresAt.UTC()
	absence.ObservedAt = absence.ObservedAt.UTC()
	wantCreate, wantDelete, wantAbsence := ops.Create, ops.Delete, ops.Absence.Observation
	wantCreate.LeaseExpiresAt = wantCreate.LeaseExpiresAt.UTC()
	wantDelete.LeaseExpiresAt = wantDelete.LeaseExpiresAt.UTC()
	wantAbsence.ObservedAt = wantAbsence.ObservedAt.UTC()
	if create != wantCreate || remove != wantDelete || absence != wantAbsence {
		return postgres.ErrReleaseCommitFence
	}
	if err := postgres.ValidateCorrelatedReleasePreflight(ctx, tx, fence, verified.Release); err != nil {
		return err
	}
	if err := verifyStoredDRAHistoryRecordsSameTx(ctx, tx, scope, ids, pin, candidate.PriorQueue, ops); err != nil {
		return err
	}
	if err := provider.RequireRecordedDRAUnprepareReceipt(ctx, tx, verifier, candidate, signed, asOf); err != nil {
		return err
	}
	// All three registry rows are now locked. Sample a shared clock after
	// every possible lock wait: a history key could expire while the driver
	// source lock was contended. Reject signing-key reuse in the same check.
	var now time.Time
	var current bool
	if err := tx.QueryRowContext(ctx, `WITH db_clock AS MATERIALIZED (
		SELECT pg_catalog.clock_timestamp() AS now
	) SELECT db_clock.now, (SELECT count(*) = 2
		FROM public.dra_history_source_keys
		WHERE tenant_id=$1 AND provider_id=$2 AND cluster_id=$3 AND namespace=$4
		  AND ((source_role=$5 AND source_id=$6 AND key_id=$7) OR
		       (source_role=$8 AND source_id=$9 AND key_id=$10))
		  AND 'sha256:' || pg_catalog.encode(pg_catalog.sha256(public_key),'hex') <> $11
		  AND valid_from <= db_clock.now AND db_clock.now < valid_until
	) AND EXISTS (
		SELECT 1 FROM public.dra_unprepare_source_keys
		WHERE tenant_id=$1 AND provider_id=$2 AND cluster_id=$3
		  AND source_id=$12 AND key_id=$13 AND driver=$14
		  AND valid_from <= db_clock.now AND db_clock.now < valid_until
	) FROM db_clock`, scope.TenantID, scope.ProviderID, scope.ClusterID, scope.Namespace,
		DRAHistoryCollector, ids[0].SourceID, ids[0].KeyID,
		DRAHistoryProvider, ids[1].SourceID, ids[1].KeyID, verified.KeySHA256,
		signed.Event.SourceID, signed.Event.KeyID, signed.Event.Driver).Scan(&now, &current); err != nil {
		return err
	}
	if !current || verifier.VerifySignedEnvelope(signed, now) != nil {
		return provider.ErrDRAReceiptSourceUntrusted
	}
	return nil
}

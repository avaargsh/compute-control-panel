package httpapi

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// readDRAHistoryKeys is a read-only preflight, not a journal commit fence.
// The transaction must use an independently provisioned registry reader;
// keys are selected using the trusted route and expected source identifiers.
// Both authorizations and the clock are sampled in one SQL statement.
func readDRAHistoryKeys(ctx context.Context, tx *sql.Tx, expected [2]DRAHistoryStatement) ([2]DRAHistoryKey, time.Time, error) {
	var zero [2]DRAHistoryKey
	reject := provider.ErrDRAReceiptSourceUntrusted
	a, b := expected[0], expected[1]
	if ctx == nil || tx == nil || a.Scope != b.Scope ||
		a.Role != DRAHistoryCollector || b.Role != DRAHistoryProvider ||
		a.SourceID == b.SourceID || a.ObservedAt.IsZero() || b.ObservedAt.IsZero() {
		return zero, time.Time{}, reject
	}
	s := a.Scope
	rows, err := tx.QueryContext(ctx, `
		WITH requested(i, role, source_id, key_id, observed_at) AS (
			VALUES (0,$5::text,$6::text,$7::text,$8::timestamptz),
			       (1,$9::text,$10::text,$11::text,$12::timestamptz)
		), db_clock AS MATERIALIZED (
			SELECT pg_catalog.clock_timestamp() AS now
		)
		SELECT r.i, k.public_key, k.valid_from, k.valid_until, db_clock.now
		FROM requested r
		JOIN public.dra_history_source_keys k
		  ON k.tenant_id=$1 AND k.provider_id=$2 AND k.cluster_id=$3 AND k.namespace=$4
		  AND k.source_role=r.role AND k.source_id=r.source_id AND k.key_id=r.key_id
		CROSS JOIN db_clock
		WHERE k.valid_from <= r.observed_at AND r.observed_at < k.valid_until
		  AND k.valid_from <= db_clock.now AND db_clock.now < k.valid_until
		  AND r.observed_at <= db_clock.now
		  AND NOT EXISTS (
		    SELECT 1 FROM public.dra_history_source_revocations v
		    WHERE v.tenant_id=k.tenant_id AND v.provider_id=k.provider_id
		      AND v.cluster_id=k.cluster_id AND v.namespace=k.namespace
		      AND v.source_role=k.source_role AND v.source_id=k.source_id AND v.key_id=k.key_id
		  )
		ORDER BY r.i
	`, s.TenantID, s.ProviderID, s.ClusterID, s.Namespace,
		a.Role, a.SourceID, a.KeyID, a.ObservedAt,
		b.Role, b.SourceID, b.KeyID, b.ObservedAt)
	if err != nil {
		return zero, time.Time{}, err
	}
	defer rows.Close()
	var keys [2]DRAHistoryKey
	var now time.Time
	count := 0
	for rows.Next() {
		var i int
		var publicKey []byte
		var from, until, clock time.Time
		if err := rows.Scan(&i, &publicKey, &from, &until, &clock); err != nil {
			return zero, time.Time{}, err
		}
		if i != count || i < 0 || i >= len(keys) || len(publicKey) != ed25519.PublicKeySize ||
			clock.IsZero() || (count != 0 && !clock.Equal(now)) {
			return zero, time.Time{}, reject
		}
		want := expected[i]
		keys[i] = DRAHistoryKey{
			Scope: want.Scope, Role: want.Role, SourceID: want.SourceID, KeyID: want.KeyID,
			PublicKey: ed25519.PublicKey(publicKey), ValidFrom: from.UTC(), ValidUntil: until.UTC(),
		}
		now = clock.UTC()
		count++
	}
	if err := rows.Err(); err != nil {
		return zero, time.Time{}, err
	}
	if count != len(keys) {
		return zero, time.Time{}, reject
	}
	return keys, now, nil
}

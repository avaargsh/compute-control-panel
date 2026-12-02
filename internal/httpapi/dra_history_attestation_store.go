package httpapi

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// readDRAHistoryAttestations reads stored statements, not trusted claims.
// The caller must recompute the expected payload from independently loaded
// records and verify both signatures against the live source registry.
func readDRAHistoryAttestations(ctx context.Context, tx *sql.Tx, scope DRAHistoryScope, deleteID string) ([2]DRAHistoryAttestation, error) {
	var zero [2]DRAHistoryAttestation
	reject := provider.ErrDRAReceiptSourceUntrusted
	if ctx == nil || tx == nil || !validProviderManageLabel(scope.TenantID) ||
		!validDRAReceiptProviderID(scope.ProviderID) || !validProviderManageID(scope.ClusterID) ||
		!validProviderManageLabel(scope.Namespace) || deleteID == "" ||
		deleteID != strings.TrimSpace(deleteID) || strings.ContainsRune(deleteID, 0) {
		return zero, reject
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT source_role, source_id, key_id, content_digest, observed_at, signature
		FROM public.dra_history_attestations
		WHERE tenant_id=$1 AND provider_id=$2 AND cluster_id=$3 AND namespace=$4
		  AND delete_operation_id=$5
		ORDER BY source_role
		LIMIT 3
	`, scope.TenantID, scope.ProviderID, scope.ClusterID, scope.Namespace, deleteID)
	if err != nil {
		return zero, err
	}
	defer rows.Close()
	var result [2]DRAHistoryAttestation
	count := 0
	roles := [2]string{DRAHistoryCollector, DRAHistoryProvider}
	for rows.Next() {
		if count >= len(result) {
			return zero, reject
		}
		a := DRAHistoryAttestation{Statement: DRAHistoryStatement{Scope: scope}}
		s := &a.Statement
		if err := rows.Scan(&s.Role, &s.SourceID, &s.KeyID, &s.ContentDigest, &s.ObservedAt, &a.Signature); err != nil {
			return zero, err
		}
		s.ObservedAt = s.ObservedAt.UTC()
		if s.Role != roles[count] || len(a.Signature) != ed25519.SignatureSize {
			return zero, reject
		}
		if _, err := draHistorySigningBytes(*s); err != nil {
			return zero, reject
		}
		result[count] = a
		count++
	}
	if err := rows.Err(); err != nil {
		return zero, err
	}
	if count != len(result) {
		return zero, reject
	}
	return result, nil
}

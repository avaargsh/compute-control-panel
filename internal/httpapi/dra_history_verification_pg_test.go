package httpapi

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestDRAHistoryVerificationPostgres(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not configured")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	suffix := providerManagementTestSuffix(t)
	scope := DRAHistoryScope{"tenant-" + suffix, "provider-" + suffix, "cluster-" + suffix, "tenant-" + suffix}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	pin := provider.KueuePreDeleteDRASnapshot{
		TenantID: scope.TenantID, ProviderID: scope.ProviderID, Namespace: scope.Namespace,
		ObservedAt: now.Add(-time.Minute).UTC(),
	}
	var queue provider.KueueQueueBindingEvidence
	queue.LocalQueue.UID = "local-a"
	var ops postgres.HistoricalReleaseOperations
	ops.Delete.Version = 4
	ops.Absence.Observation.ObservedAt = now.Add(-time.Second).UTC()
	digests, err := draHistoryContentDigests(scope, pin, queue, ops)
	if err != nil {
		t.Fatal(err)
	}
	var identities [2]DRAHistorySourceIdentity
	var attestations [2]DRAHistoryAttestation
	for i, role := range []string{DRAHistoryCollector, DRAHistoryProvider} {
		key, private, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		identity := DRAHistorySourceIdentity{SourceID: role + "-" + suffix, KeyID: "key-" + suffix}
		identities[i] = identity
		observed := pin.ObservedAt
		if i == 1 {
			observed = ops.Absence.Observation.ObservedAt
		}
		statement := DRAHistoryStatement{Scope: scope, Role: role, SourceID: identity.SourceID, KeyID: identity.KeyID, ContentDigest: digests[i], ObservedAt: observed}
		payload, err := draHistorySigningBytes(statement)
		if err != nil {
			t.Fatal(err)
		}
		attestations[i] = DRAHistoryAttestation{Statement: statement, Signature: ed25519.Sign(private, payload)}
		if _, err := tx.ExecContext(ctx, `INSERT INTO public.dra_history_source_keys
			(tenant_id,provider_id,cluster_id,namespace,source_role,source_id,key_id,public_key,valid_from,valid_until)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, scope.TenantID, scope.ProviderID, scope.ClusterID,
			scope.Namespace, role, identity.SourceID, identity.KeyID, []byte(key), now.Add(-time.Hour), now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL ROLE ccp_dra_history_reader"); err != nil {
		t.Fatal(err)
	}
	if err := verifyDRAHistoryRecords(ctx, tx, scope, identities, pin, queue, ops, attestations); err != nil {
		t.Fatalf("exact records rejected: %v", err)
	}
	t.Run("changed queue", func(t *testing.T) {
		changed := queue
		changed.LocalQueue.UID = "successor"
		if err := verifyDRAHistoryRecords(ctx, tx, scope, identities, pin, changed, ops, attestations); err == nil {
			t.Fatal("tampered queue accepted")
		}
	})
	t.Run("changed delete version", func(t *testing.T) {
		changed := ops
		changed.Delete.Version++
		if err := verifyDRAHistoryRecords(ctx, tx, scope, identities, pin, queue, changed, attestations); err == nil {
			t.Fatal("tampered operation accepted")
		}
	})
	t.Run("untrusted signer hint", func(t *testing.T) {
		changed := identities
		changed[0].KeyID = "unknown"
		if err := verifyDRAHistoryRecords(ctx, tx, scope, changed, pin, queue, ops, attestations); err == nil {
			t.Fatal("unknown key accepted")
		}
	})
	if _, err := tx.ExecContext(ctx, "RESET ROLE"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO public.dra_history_source_revocations
		(tenant_id,provider_id,cluster_id,namespace,source_role,source_id,key_id,reason)
		VALUES ($1,$2,$3,$4,$5,$6,$7,'test revocation')`, scope.TenantID, scope.ProviderID, scope.ClusterID,
		scope.Namespace, DRAHistoryProvider, identities[1].SourceID, identities[1].KeyID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL ROLE ccp_dra_history_reader"); err != nil {
		t.Fatal(err)
	}
	if err := verifyDRAHistoryRecords(ctx, tx, scope, identities, pin, queue, ops, attestations); err == nil {
		t.Fatal("revoked observer accepted")
	}
}

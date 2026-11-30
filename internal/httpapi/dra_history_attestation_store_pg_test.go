package httpapi

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestDRAHistoryAttestationStorePostgres(t *testing.T) {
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
	deleteID := "delete-" + suffix
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	var want [2]DRAHistoryAttestation
	for i, role := range []string{DRAHistoryCollector, DRAHistoryProvider} {
		key, private, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		s := DRAHistoryStatement{Scope: scope, Role: role, SourceID: role + "-" + suffix, KeyID: "key-" + suffix, ContentDigest: "sha256:" + strings.Repeat("a", 64), ObservedAt: now.Add(-time.Minute).UTC()}
		payload, err := draHistorySigningBytes(s)
		if err != nil {
			t.Fatal(err)
		}
		want[i] = DRAHistoryAttestation{Statement: s, Signature: ed25519.Sign(private, payload)}
		if _, err := tx.ExecContext(ctx, `INSERT INTO public.dra_history_source_keys
			(tenant_id,provider_id,cluster_id,namespace,source_role,source_id,key_id,public_key,valid_from,valid_until)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, scope.TenantID, scope.ProviderID, scope.ClusterID,
			scope.Namespace, role, s.SourceID, s.KeyID, []byte(key), now.Add(-time.Hour), now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO public.dra_history_attestations
			(tenant_id,provider_id,cluster_id,namespace,delete_operation_id,source_role,source_id,key_id,content_digest,observed_at,signature)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, scope.TenantID, scope.ProviderID, scope.ClusterID,
			scope.Namespace, deleteID, role, s.SourceID, s.KeyID, s.ContentDigest, s.ObservedAt, want[i].Signature); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL ROLE ccp_dra_history_reader"); err != nil {
		t.Fatal(err)
	}
	got, err := readDRAHistoryAttestations(ctx, tx, scope, deleteID)
	if err != nil {
		t.Fatal(err)
	}
	for i := range want {
		if got[i].Statement != want[i].Statement || string(got[i].Signature) != string(want[i].Signature) {
			t.Fatalf("history readback mismatch: %d", i)
		}
	}
	if _, err := readDRAHistoryAttestations(ctx, tx, scope, deleteID+"-other"); err == nil {
		t.Fatal("wrong DELETE accepted")
	}
	foreign := scope
	foreign.ClusterID = "other"
	if _, err := readDRAHistoryAttestations(ctx, tx, foreign, deleteID); err == nil {
		t.Fatal("wrong cluster accepted")
	}
	if _, err := tx.ExecContext(ctx, "SAVEPOINT negative"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM public.dra_history_attestations WHERE delete_operation_id=$1", deleteID); err == nil {
		t.Fatal("reader can delete attestations")
	}
	if _, err := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT negative"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "RESET ROLE"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM public.dra_history_attestations WHERE delete_operation_id=$1", deleteID); err == nil {
		t.Fatal("immutable attestation can be deleted")
	}
}

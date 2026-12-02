package httpapi

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestDRAHistoryRegistryPostgres(t *testing.T) {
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
	var expected [2]DRAHistoryStatement
	for i, role := range []string{DRAHistoryCollector, DRAHistoryProvider} {
		key, _, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		expected[i] = DRAHistoryStatement{Scope: scope, Role: role, SourceID: role + "-" + suffix, KeyID: "key-" + suffix, ObservedAt: now.Add(-time.Minute)}
		if _, err := tx.ExecContext(ctx, `INSERT INTO public.dra_history_source_keys
			(tenant_id,provider_id,cluster_id,namespace,source_role,source_id,key_id,public_key,valid_from,valid_until)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, scope.TenantID, scope.ProviderID, scope.ClusterID,
			scope.Namespace, role, expected[i].SourceID, expected[i].KeyID, []byte(key), now.Add(-time.Hour), now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	assertState := func(query, state string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, "SAVEPOINT negative"); err != nil {
			t.Fatal(err)
		}
		_, err := tx.ExecContext(ctx, query, args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != state {
			t.Fatalf("expected SQLSTATE %s, got %v", state, err)
		}
		if _, err := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT negative"); err != nil {
			t.Fatal(err)
		}
	}
	assertState("UPDATE public.dra_history_source_keys SET valid_until=valid_until WHERE tenant_id=$1", "55000", scope.TenantID)
	assertState("DELETE FROM public.dra_history_source_keys WHERE tenant_id=$1", "55000", scope.TenantID)
	assertState("TRUNCATE public.dra_history_source_keys CASCADE", "55000")
	if _, err := tx.ExecContext(ctx, "SET LOCAL ROLE ccp_dra_history_reader"); err != nil {
		t.Fatal(err)
	}
	keys, asOf, err := readDRAHistoryKeys(ctx, tx, expected)
	if err != nil || asOf.Before(now) || keys[0].Role != DRAHistoryCollector || keys[1].Role != DRAHistoryProvider {
		t.Fatalf("read keys: %+v %v %v", keys, asOf, err)
	}
	foreign := expected
	foreign[0].Scope.TenantID = "foreign"
	if _, _, err := readDRAHistoryKeys(ctx, tx, foreign); err == nil {
		t.Fatal("foreign scope accepted")
	}
	assertState("DELETE FROM public.dra_history_source_keys WHERE tenant_id=$1", "42501", scope.TenantID)
	assertState("SELECT * FROM public.dra_unprepare_source_keys", "42501")
	if _, err := tx.ExecContext(ctx, "RESET ROLE"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO public.dra_history_source_revocations
		(tenant_id,provider_id,cluster_id,namespace,source_role,source_id,key_id,reason)
		VALUES ($1,$2,$3,$4,$5,$6,$7,'test revocation')`, scope.TenantID, scope.ProviderID, scope.ClusterID,
		scope.Namespace, expected[0].Role, expected[0].SourceID, expected[0].KeyID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL ROLE ccp_dra_history_reader"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readDRAHistoryKeys(ctx, tx, expected); err == nil {
		t.Fatal("revoked key accepted")
	}
}

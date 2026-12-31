package httpapi

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestDRAHistorySameTxPostgres(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not configured")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, name := range []string{"holds_both_locks", "collector_revoked_first", "provider_revoked_first", "repeatable_read", "serializable", "reader_denied", "lock_only_role", "stored_pair", "stored_pair_nanoseconds", "stored_pair_wrong_timestamp"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			suffix := providerManagementTestSuffix(t)
			scope := DRAHistoryScope{"tenant-" + suffix, "provider-" + suffix, "cluster-" + suffix, "tenant-" + suffix}
			var now time.Time
			if err := db.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
				t.Fatal(err)
			}
			pin := provider.KueuePreDeleteDRASnapshot{
				TenantID: scope.TenantID, ProviderID: scope.ProviderID, Namespace: scope.Namespace,
				ObservedAt: now.Add(-time.Minute).UTC(),
			}
			var queue provider.KueueQueueBindingEvidence
			queue.LocalQueue.UID = "local-a"
			var ops postgres.HistoricalReleaseOperations
			pin.DeleteOperationID = "delete-" + suffix
			ops.Delete.ID = pin.DeleteOperationID
			ops.Delete.Version = 4
			ops.Absence.Observation.ObservedAt = now.Add(-time.Second).UTC()
			if name == "stored_pair_nanoseconds" || name == "stored_pair_wrong_timestamp" {
				ops.Absence.Observation.ObservedAt = ops.Absence.Observation.ObservedAt.Add(855 * time.Nanosecond)
			}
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
				if _, err := db.ExecContext(ctx, `INSERT INTO public.dra_history_source_keys
					(tenant_id,provider_id,cluster_id,namespace,source_role,source_id,key_id,public_key,valid_from,valid_until)
					VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, scope.TenantID, scope.ProviderID, scope.ClusterID,
					scope.Namespace, role, identity.SourceID, identity.KeyID, []byte(key), now.Add(-time.Hour), now.Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			verify := func(tx *sql.Tx) error {
				return verifyDRAHistoryRecordsSameTx(ctx, tx, scope, identities, pin, queue, ops, attestations)
			}
			revoke := func(tx *sql.Tx, i int) error {
				_, err := tx.ExecContext(ctx, `INSERT INTO public.dra_history_source_revocations
					(tenant_id,provider_id,cluster_id,namespace,source_role,source_id,key_id,reason)
					VALUES ($1,$2,$3,$4,$5,$6,$7,'disposable concurrent revocation')`, scope.TenantID, scope.ProviderID, scope.ClusterID,
					scope.Namespace, attestations[i].Statement.Role, identities[i].SourceID, identities[i].KeyID)
				return err
			}
			begin := func(level sql.IsolationLevel) *sql.Tx {
				t.Helper()
				tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: level})
				if err != nil {
					t.Fatal(err)
				}
				return tx
			}
			if name == "reader_denied" || name == "repeatable_read" || name == "serializable" {
				level := sql.LevelReadCommitted
				if name == "repeatable_read" {
					level = sql.LevelRepeatableRead
				} else if name == "serializable" {
					level = sql.LevelSerializable
				}
				tx := begin(level)
				defer tx.Rollback()
				if name == "reader_denied" {
					if _, err := tx.ExecContext(ctx, "SET LOCAL ROLE ccp_dra_history_reader"); err != nil {
						t.Fatal(err)
					}
					var pgErr *pgconn.PgError
					if err := verify(tx); !errors.As(err, &pgErr) || pgErr.Code != "42501" {
						t.Fatalf("SELECT-only reader acquired authority locks: %v", err)
					}
				} else if err := verify(tx); !errors.Is(err, provider.ErrDRAReceiptSourceUntrusted) {
					t.Fatalf("fixed-snapshot transaction accepted: %v", err)
				}
				return
			}
			if name == "stored_pair" || name == "stored_pair_nanoseconds" || name == "stored_pair_wrong_timestamp" {
				tx := begin(sql.LevelReadCommitted)
				defer tx.Rollback()
				check := func() error {
					return verifyStoredDRAHistoryRecordsSameTx(ctx, tx, scope, identities, pin, queue, ops)
				}
				if err := check(); !errors.Is(err, provider.ErrDRAReceiptSourceUntrusted) {
					t.Fatalf("missing stored pair accepted: %v", err)
				}
				for i, a := range attestations {
					st := a.Statement
					if name == "stored_pair_wrong_timestamp" && i == 1 {
						st.ObservedAt = st.ObservedAt.Add(time.Microsecond)
					}
					if _, err := tx.ExecContext(ctx, `INSERT INTO public.dra_history_attestations
						(tenant_id,provider_id,cluster_id,namespace,delete_operation_id,source_role,source_id,key_id,content_digest,observed_at,signature)
						VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
						scope.TenantID, scope.ProviderID, scope.ClusterID, scope.Namespace, pin.DeleteOperationID,
						st.Role, st.SourceID, st.KeyID, st.ContentDigest, st.ObservedAt, a.Signature); err != nil {
						t.Fatal(err)
					}
					if i == 0 {
						if err := check(); !errors.Is(err, provider.ErrDRAReceiptSourceUntrusted) {
							t.Fatalf("one stored signature accepted: %v", err)
						}
					}
				}
				if name == "stored_pair_wrong_timestamp" {
					if err := check(); !errors.Is(err, provider.ErrDRAReceiptSourceUntrusted) {
						t.Fatalf("wrong durable timestamp accepted: %v", err)
					}
					return
				}
				if err := check(); err != nil {
					t.Fatalf("exact durable pair rejected: %v", err)
				}
				changedOps := ops
				changedOps.Absence.Observation.ObservedAt = ops.Absence.Observation.ObservedAt.Add(time.Nanosecond)
				if err := verifyStoredDRAHistoryRecordsSameTx(ctx, tx, scope, identities, pin, queue, changedOps); !errors.Is(err, provider.ErrDRAReceiptSourceUntrusted) {
					t.Fatalf("different exact source timestamp accepted: %v", err)
				}
				changed := pin
				changed.DeleteOperationID += "-other"
				if err := verifyStoredDRAHistoryRecordsSameTx(ctx, tx, scope, identities, changed, queue, ops); !errors.Is(err, provider.ErrDRAReceiptSourceUntrusted) {
					t.Fatalf("different DELETE accepted: %v", err)
				}
				changedQueue := queue
				changedQueue.LocalQueue.UID = "successor"
				if err := verifyStoredDRAHistoryRecordsSameTx(ctx, tx, scope, identities, pin, changedQueue, ops); !errors.Is(err, provider.ErrDRAReceiptSourceUntrusted) {
					t.Fatalf("changed stored payload accepted: %v", err)
				}
				changedIDs := identities
				changedIDs[0].KeyID = "untrusted"
				if err := verifyStoredDRAHistoryRecordsSameTx(ctx, tx, scope, changedIDs, pin, queue, ops); !errors.Is(err, provider.ErrDRAReceiptSourceUntrusted) {
					t.Fatalf("different policy identity accepted: %v", err)
				}
				return
			}
			if name == "lock_only_role" {
				// Transaction-local role creation and grants are disposable
				// test scaffolding; no production role or membership is added.
				tx := begin(sql.LevelReadCommitted)
				defer tx.Rollback()
				roleName := "ccp_history_fence_" + suffix
				role := pgx.Identifier{roleName}.Sanitize()
				for _, query := range []string{
					"CREATE ROLE " + role + " NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS",
					"GRANT USAGE ON SCHEMA public TO " + role,
					"GRANT SELECT ON public.dra_history_source_keys, public.dra_history_source_revocations TO " + role,
					"GRANT UPDATE (key_id) ON public.dra_history_source_keys TO " + role,
					"SET LOCAL ROLE " + role,
				} {
					if _, err := tx.ExecContext(ctx, query); err != nil {
						t.Fatal(err)
					}
				}
				if err := verify(tx); err != nil {
					t.Fatalf("lock-only role could not verify history: %v", err)
				}
				assertDenied := func(query, state string, args ...any) {
					t.Helper()
					if _, err := tx.ExecContext(ctx, "SAVEPOINT fence_negative"); err != nil {
						t.Fatal(err)
					}
					_, err := tx.ExecContext(ctx, query, args...)
					var pgErr *pgconn.PgError
					if !errors.As(err, &pgErr) || pgErr.Code != state {
						t.Fatalf("expected SQLSTATE %s: %v", state, err)
					}
					if _, err := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT fence_negative"); err != nil {
						t.Fatal(err)
					}
					if _, err := tx.ExecContext(ctx, "RELEASE SAVEPOINT fence_negative"); err != nil {
						t.Fatal(err)
					}
				}
				// The column grant permits FOR UPDATE, but the immutable
				// trigger must still reject even a no-op key rewrite.
				assertDenied("UPDATE public.dra_history_source_keys SET key_id=key_id WHERE tenant_id=$1", "55000", scope.TenantID)
				assertDenied("UPDATE public.dra_history_source_keys SET valid_until=valid_until WHERE tenant_id=$1", "42501", scope.TenantID)
				assertDenied("DELETE FROM public.dra_history_source_keys WHERE tenant_id=$1", "42501", scope.TenantID)
				assertDenied("TRUNCATE public.dra_history_source_keys CASCADE", "42501")
				assertDenied("INSERT INTO public.dra_history_source_revocations (tenant_id,provider_id,cluster_id,namespace,source_role,source_id,key_id,reason) VALUES ($1,$2,$3,$4,$5,$6,$7,'unauthorized')", "42501", scope.TenantID, scope.ProviderID, scope.ClusterID, scope.Namespace, DRAHistoryCollector, identities[0].SourceID, identities[0].KeyID)
				assertDenied("UPDATE public.compute_allocations SET phase='RELEASED' WHERE tenant_id=$1", "42501", scope.TenantID)
				assertDenied("SELECT * FROM public.dra_unprepare_source_keys", "42501")
				// Exercise actual FK contention under the restricted role,
				// not merely successful execution of SELECT FOR UPDATE.
				for i := range identities {
					contender := begin(sql.LevelReadCommitted)
					if _, err := contender.ExecContext(ctx, "SET LOCAL lock_timeout='300ms'"); err != nil {
						_ = contender.Rollback()
						t.Fatal(err)
					}
					err := revoke(contender, i)
					_ = contender.Rollback()
					var pgErr *pgconn.PgError
					if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
						t.Fatalf("restricted fence failed to block revocation %d: %v", i, err)
					}
				}
				if err := tx.Rollback(); err != nil {
					t.Fatal(err)
				}
				var exists bool
				if err := db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname=$1)", roleName).Scan(&exists); err != nil || exists {
					t.Fatalf("disposable fence role persisted after rollback: exists=%t err=%v", exists, err)
				}
				after := begin(sql.LevelReadCommitted)
				defer after.Rollback()
				for i := range identities {
					if err := revoke(after, i); err != nil {
						t.Fatalf("revocation %d remained blocked after rollback: %v", i, err)
					}
				}
				return
			}
			if name == "holds_both_locks" {
				holder := begin(sql.LevelReadCommitted)
				defer holder.Rollback()
				if err := verify(holder); err != nil {
					t.Fatal(err)
				}
				for i := range identities {
					contender := begin(sql.LevelReadCommitted)
					if _, err := contender.ExecContext(ctx, "SET LOCAL lock_timeout='300ms'"); err != nil {
						_ = contender.Rollback()
						t.Fatal(err)
					}
					err := revoke(contender, i)
					_ = contender.Rollback()
					var pgErr *pgconn.PgError
					if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
						t.Fatalf("source %d revocation did not wait: %v", i, err)
					}
				}
				if err := holder.Rollback(); err != nil {
					t.Fatal(err)
				}
				after := begin(sql.LevelReadCommitted)
				defer after.Rollback()
				if err := revoke(after, 0); err != nil {
					t.Fatal(err)
				}
				if err := revoke(after, 1); err != nil {
					t.Fatal(err)
				}
				return
			}
			i := 0
			if name == "provider_revoked_first" {
				i = 1
			}
			revocation := begin(sql.LevelReadCommitted)
			defer revocation.Rollback()
			if err := revoke(revocation, i); err != nil {
				t.Fatal(err)
			}
			contender := begin(sql.LevelReadCommitted)
			defer contender.Rollback()
			var pid int
			if err := contender.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- verify(contender) }()
			poll := time.NewTicker(30 * time.Millisecond)
			defer poll.Stop()
			for {
				var waiting bool
				if err := db.QueryRowContext(ctx, `SELECT EXISTS (
					SELECT 1 FROM pg_catalog.pg_stat_activity WHERE pid=$1 AND wait_event_type='Lock'
					AND query ILIKE '%FROM requested r%')`, pid).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("did not wait for revocation: %v", err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-poll.C:
				}
			}
			if err := revocation.Commit(); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if !errors.Is(err, provider.ErrDRAReceiptSourceUntrusted) {
					t.Fatalf("committed revocation did not win: %v", err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

#!/usr/bin/env bash
# Only for disposable PG16 CI. Rehearse candidate SQL with the existing
# checksummed runner without reserving a global numbered migration.
set -euo pipefail
export PGHOST=127.0.0.1 PGUSER=postgres
: "${PGPASSWORD:?requires disposable PostgreSQL service}"
cd "$(dirname "${BASH_SOURCE[0]}")/.."
db=ccp_pool_upgrade_ci
psql_ci() { psql -X --set=ON_ERROR_STOP=1 "$@"; }
test "$(psql_ci -d postgres -Atc "SELECT count(*) FROM pg_catalog.pg_database WHERE datname='$db'")" = 0
test "$(psql_ci -d postgres -Atc "SELECT count(*) FROM pg_catalog.pg_roles WHERE rolname IN ('ccp_pool_grant_owner','ccp_pool_grant_reader')")" = 0
dir="$(mktemp -d)"
cleanup() {
  rm -rf "$dir"
  dropdb --if-exists --force "$db"
  psql_ci -d postgres -c 'DROP ROLE IF EXISTS ccp_pool_grant_reader, ccp_pool_grant_owner'
}
trap cleanup EXIT
createdb "$db"
mkdir "$dir/migrations"
cp migrations/[0-9][0-9][0-9][0-9]_*.sql "$dir/migrations/"
go build -o "$dir/migrate" ./cmd/migrate
export DATABASE_URL="postgres://postgres:$PGPASSWORD@127.0.0.1:5432/$db?sslmode=disable"
export MIGRATIONS_DIR="$dir/migrations"
"$dir/migrate"
ledger() {
  psql_ci -d "$db" -Atc 'SELECT version,name,checksum,applied_at FROM public.schema_migrations ORDER BY version'
}
ledger > "$dir/before"
last="$(psql_ci -d "$db" -Atc 'SELECT max(version) FROM public.schema_migrations')"
next=$((last + 1))
candidate="$(printf '%04d_pool_upgrade_rehearsal.sql' "$next")"
# A single transaction avoids a partially installed resource/authorization
# schema if any of the four candidate components fails.
for component in versioned_compute_resources compute_pool_read_grants compute_pool_source_policies compute_pool_host_routes; do
  cat "migrations/candidates/$component.sql" >> "$dir/migrations/$candidate"
  printf '\n' >> "$dir/migrations/$candidate"
done
# Missing cluster roles must fail within the migration transaction, including
# rolling back the resource tables created before the grant role preflight.
if "$dir/migrate" > "$dir/failure" 2>&1; then
  echo 'missing role upgrade unexpectedly succeeded' >&2; exit 1
fi
grep -F 'pool role preflight: restricted roles missing or unsafe' "$dir/failure"
ledger > "$dir/failed"
cmp "$dir/before" "$dir/failed"
test "$(psql_ci -d "$db" -Atc "SELECT to_regclass('public.compute_projects') IS NULL AND to_regclass('public.compute_pool_read_grants') IS NULL")" = t
psql_ci -d postgres --single-transaction -f migrations/candidates/compute_pool_roles.sql
"$dir/migrate"
ledger > "$dir/after"
head -n "$last" "$dir/after" > "$dir/history"
cmp "$dir/before" "$dir/history"
test "$(wc -l < "$dir/after")" -eq "$next"
sum="$(sha256sum "$dir/migrations/$candidate" | cut -d' ' -f1)"
test "$(psql_ci -d "$db" -Atc "SELECT checksum FROM public.schema_migrations WHERE version=$next AND name='$candidate'")" = "$sum"
test "$(psql_ci -d "$db" -Atc "SELECT count(*) FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_roles r ON r.oid=p.proowner JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname='public' AND p.proname IN ('compute_pool_read_authority','compute_pool_source_authority','compute_pool_host_routes') AND r.rolname='ccp_pool_grant_owner' AND p.prosecdef")" = 3
"$dir/migrate"
ledger > "$dir/replay"
cmp "$dir/after" "$dir/replay"
printf '\n-- intentional rehearsal checksum drift\n' >> "$dir/migrations/$candidate"
if "$dir/migrate" > "$dir/drift" 2>&1; then
  echo 'checksum drift unexpectedly accepted' >&2; exit 1
fi
grep -F 'applied migration checksum differs from file' "$dir/drift"
ledger > "$dir/drift-ledger"
cmp "$dir/after" "$dir/drift-ledger"
echo 'pool_migration_rehearsal=PASS postgres=real runner=existing rollback=verified history=preserved replay=noop checksum_drift=denied host_routes=installed production=false'

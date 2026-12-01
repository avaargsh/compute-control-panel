#!/usr/bin/env bash
# Disposable PG16 CI only. Never run against a shared or production cluster.
set -euo pipefail
export PGHOST=127.0.0.1 PGUSER=postgres
: "${PGPASSWORD:?requires disposable PostgreSQL service}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"
db1=ccp_pool_split_a_ci
db2=ccp_pool_split_b_ci
psql_ci() { psql -X --set=ON_ERROR_STOP=1 "$@"; }
# Fail before cleanup registration if any pre-existing state is discovered.
test "$(psql_ci -d postgres -Atc "SELECT count(*) FROM pg_catalog.pg_database WHERE datname IN ('$db1','$db2')")" = 0
test "$(psql_ci -d postgres -Atc "SELECT count(*) FROM pg_catalog.pg_roles WHERE rolname IN ('ccp_pool_grant_owner','ccp_pool_grant_reader')")" = 0
log="$(mktemp)"
cleanup() {
  rm -f "$log"
  dropdb --if-exists --force "$db1"
  dropdb --if-exists --force "$db2"
  psql_ci -d postgres -c 'DROP ROLE IF EXISTS ccp_pool_grant_reader, ccp_pool_grant_owner'
}
trap cleanup EXIT
createdb "$db1"
createdb "$db2"
for db in "$db1" "$db2"; do
  psql_ci -d "$db" --single-transaction \
    -f migrations/0004_workload_service_identity_directory.sql \
    -f migrations/0005_provider_registry_drain.sql \
    -f migrations/candidates/versioned_compute_resources.sql
done
install_grants() {
  psql_ci -d "$1" --single-transaction -f migrations/candidates/compute_pool_read_grants.sql -f migrations/candidates/compute_pool_source_policies.sql
}
# A database-local install must never create missing cluster roles.
if install_grants "$db1" >"$log" 2>&1; then
  echo "missing role install unexpectedly succeeded" >&2; exit 1
fi
grep -F 'pool role preflight: restricted roles missing or unsafe' "$log"
test "$(psql_ci -d "$db1" -Atc "SELECT to_regclass('public.compute_pool_read_grants') IS NULL")" = t
psql_ci -d postgres --single-transaction -f migrations/candidates/compute_pool_roles.sql
install_grants "$db1"
# A compromised pre-existing role must be refused, never silently repaired.
psql_ci -d postgres -c 'ALTER ROLE ccp_pool_grant_owner LOGIN'
if install_grants "$db2" >"$log" 2>&1; then
  echo "unsafe owner install unexpectedly succeeded" >&2; exit 1
fi
grep -F 'pool role preflight: restricted roles missing or unsafe' "$log"
test "$(psql_ci -d "$db2" -Atc "SELECT to_regclass('public.compute_pool_read_grants') IS NULL")" = t
test "$(psql_ci -d postgres -Atc "SELECT rolcanlogin FROM pg_catalog.pg_roles WHERE rolname='ccp_pool_grant_owner'")" = t
psql_ci -d postgres -c 'ALTER ROLE ccp_pool_grant_owner NOLOGIN'
install_grants "$db2"
for db in "$db1" "$db2"; do
  test "$(psql_ci -d "$db" -Atc "SELECT count(*) FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_roles r ON r.oid=p.proowner JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname='public' AND p.proname IN ('compute_pool_read_authority','compute_pool_source_authority') AND r.rolname='ccp_pool_grant_owner' AND p.prosecdef")" = 2
done
echo 'pool_role_split=PASS postgres=real databases=2 missing=denied drift=denied rollback=verified roles=shared'

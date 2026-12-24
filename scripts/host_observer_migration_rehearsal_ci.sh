#!/usr/bin/env bash
# Disposable PostgreSQL 16 only. Use the real checksummed migration runner,
# but assign the Observer candidate a temporary next version, never a repo version.
set -euo pipefail
test "${CCP_OBSERVER_REHEARSAL_DISPOSABLE_CI:-}" = 1
export PGHOST=127.0.0.1 PGPORT=5432 PGUSER=postgres
: "${PGPASSWORD:?requires disposable PostgreSQL service}"
cd "$(dirname "${BASH_SOURCE[0]}")/.."
psql_ci() { psql -X --set=ON_ERROR_STOP=1 "$@"; }
version="$(psql_ci -d postgres -Atc 'SHOW server_version_num')"
[[ "$version" =~ ^160[0-9]{3}$ ]]
upgrade=ccp_observer_upgrade_ci
fresh=ccp_observer_fresh_ci
test "$(psql_ci -d postgres -Atc "SELECT count(*) FROM pg_catalog.pg_database WHERE datname IN ('$upgrade','$fresh')")" = 0
test "$(psql_ci -d postgres -Atc "SELECT count(*) FROM pg_catalog.pg_roles WHERE rolname='ccp_host_observer'")" = 0
work="$(mktemp -d)"
upgrade_created=0
fresh_created=0
role_touched=0
cleanup() {
  local rc=$?
  trap - EXIT
  if (( fresh_created )); then dropdb --force "$fresh" || rc=1; fi
  if (( upgrade_created )); then dropdb --force "$upgrade" || rc=1; fi
  if (( role_touched )); then
    psql_ci -d postgres -c 'DROP ROLE IF EXISTS ccp_host_observer' || rc=1
  fi
  rm -rf "$work" || rc=1
  exit "$rc"
}
trap cleanup EXIT
createdb "$upgrade"
upgrade_created=1
createdb "$fresh"
fresh_created=1
mkdir "$work/migrations"
shopt -s nullglob
numbered=(migrations/[0-9][0-9][0-9][0-9]_*.sql)
test "${#numbered[@]}" -gt 0
cp "${numbered[@]}" "$work/migrations/"
go build -o "$work/migrate" ./cmd/migrate
run_migrate() {
  DATABASE_URL="postgres://postgres:$PGPASSWORD@127.0.0.1:5432/$1?sslmode=disable" \
    MIGRATIONS_DIR="$work/migrations" "$work/migrate"
}
ledger() {
  psql_ci -d "$1" -Atc 'SELECT version,name,checksum,applied_at FROM public.schema_migrations ORDER BY version'
}
lineage() {
  psql_ci -d "$1" -Atc 'SELECT version,name,checksum FROM public.schema_migrations ORDER BY version'
}
require_observer() {
  test "$(psql_ci -d "$1" -Atc "
    SELECT p.prosecdef AND r.rolname='ccp_host_session_guard_owner'
      AND p.proconfig=ARRAY['search_path=pg_catalog, pg_temp']
      AND pg_catalog.has_function_privilege('ccp_host_observer',p.oid,'EXECUTE')
      AND NOT pg_catalog.has_function_privilege('ccp_host_session_writer',p.oid,'EXECUTE')
      AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.aclexplode(p.proacl) a
        WHERE a.grantee=0 OR a.is_grantable
           OR a.grantee NOT IN (p.proowner,'ccp_host_observer'::regrole)
      )
    FROM pg_catalog.pg_proc p
    JOIN pg_catalog.pg_roles r ON r.oid=p.proowner
    WHERE p.oid='public.compute_host_observer_snapshot(text,text,text,text,text,text)'::regprocedure")" = t
  test "$(psql_ci -d "$1" -Atc "
    SELECT NOT rolcanlogin AND NOT rolinherit AND NOT rolsuper
      AND NOT rolcreatedb AND NOT rolcreaterole AND NOT rolreplication AND NOT rolbypassrls
    FROM pg_catalog.pg_roles WHERE rolname='ccp_host_observer'")" = t
  test "$(psql_ci -d "$1" -Atc "
    SELECT NOT pg_catalog.has_table_privilege('ccp_host_observer','public.compute_host_sessions','SELECT')
      AND NOT pg_catalog.has_column_privilege('ccp_host_observer','public.compute_host_session_heartbeats','digest','SELECT')
      AND NOT pg_catalog.has_sequence_privilege('ccp_host_observer','public.compute_host_identity_subject_grant_audit_event_id_seq','USAGE')")" = t
  # Exercise the function using the group role, without enabling a LOGIN.
  test "$(psql_ci -d "$1" -qAtc "SET ROLE ccp_host_observer; SELECT count(*) FROM public.compute_host_observer_snapshot('absent','absent','absent','absent','absent','absent')")" = 0
}
run_migrate "$upgrade"
ledger "$upgrade" > "$work/before"
last="$(psql_ci -d "$upgrade" -Atc 'SELECT max(version) FROM public.schema_migrations')"
test "$last" -eq "${#numbered[@]}"
next=$((last + 1))
candidate="$(printf '%04d_host_observer_rehearsal.sql' "$next")"
cp migrations/candidates/host_observer.sql "$work/migrations/$candidate"
# Unsafe existing role must fail atomically, leaving prior migration history.
psql_ci -d postgres -c 'CREATE ROLE ccp_host_observer LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS'
role_touched=1
if run_migrate "$upgrade" > "$work/unsafe" 2>&1; then
  echo 'unsafe observer upgrade unexpectedly succeeded' >&2
  exit 1
fi
grep -F 'unsafe HostObserver role attributes' "$work/unsafe"
ledger "$upgrade" > "$work/failed"
cmp "$work/before" "$work/failed"
test "$(psql_ci -d "$upgrade" -Atc "SELECT to_regprocedure('public.compute_host_observer_snapshot(text,text,text,text,text,text)') IS NULL")" = t
psql_ci -d postgres -c 'DROP ROLE ccp_host_observer'
# First upgrade creates the safe group; fresh installation must reuse it.
run_migrate "$upgrade"
require_observer "$upgrade"
ledger "$upgrade" > "$work/after"
head -n "$last" "$work/after" > "$work/history"
cmp "$work/before" "$work/history"
test "$(wc -l < "$work/after")" -eq "$next"
sum="$(sha256sum "$work/migrations/$candidate" | cut -d' ' -f1)"
test "$(psql_ci -d "$upgrade" -Atc "SELECT checksum FROM public.schema_migrations WHERE version=$next AND name='$candidate'")" = "$sum"
role_oid="$(psql_ci -d postgres -Atc "SELECT oid FROM pg_catalog.pg_roles WHERE rolname='ccp_host_observer'")"
test -n "$role_oid"
run_migrate "$fresh"
require_observer "$fresh"
test "$(psql_ci -d postgres -Atc "SELECT oid FROM pg_catalog.pg_roles WHERE rolname='ccp_host_observer'")" = "$role_oid"
lineage "$upgrade" > "$work/upgrade-lineage"
lineage "$fresh" > "$work/fresh-lineage"
cmp "$work/upgrade-lineage" "$work/fresh-lineage"
ledger "$fresh" > "$work/fresh-before"
run_migrate "$upgrade"
run_migrate "$fresh"
ledger "$upgrade" > "$work/upgrade-replay"
ledger "$fresh" > "$work/fresh-replay"
cmp "$work/after" "$work/upgrade-replay"
cmp "$work/fresh-before" "$work/fresh-replay"
printf '\n-- intentional rehearsal checksum drift\n' >> "$work/migrations/$candidate"
if run_migrate "$upgrade" > "$work/drift" 2>&1; then
  echo 'observer checksum drift unexpectedly succeeded' >&2
  exit 1
fi
grep -F 'applied migration checksum differs from file' "$work/drift"
ledger "$upgrade" > "$work/drift-after"
cmp "$work/after" "$work/drift-after"
echo 'host_observer_migration=PASS postgres=real databases=2 roles=shared unsafe=denied rollback=verified fresh=verified upgrade=verified replay=noop checksum_drift=denied candidate_sql=source_only production=false'

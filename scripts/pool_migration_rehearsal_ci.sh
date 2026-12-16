#!/usr/bin/env bash
# Only for disposable PG16 CI. Rehearse candidate SQL with the existing
# checksummed runner without reserving a global numbered migration.
set -euo pipefail
test "${CCP_POOL_REHEARSAL_DISPOSABLE_CI:-}" = 1
export PGHOST=127.0.0.1 PGPORT=5432 PGUSER=postgres
: "${PGPASSWORD:?requires disposable PostgreSQL service}"
test "$#" -ge 1 && test "$#" -le 2
baseline="$(cd "${1:?requires a checked-out main migration baseline}" && pwd)"
# Optional second argument is the trusted same-job candidate archive, not
# an arbitrary downloaded file. Verify its checksums and exact source.
archive=""
if (( $# == 2 )); then
  test -f "$2" && test ! -L "$2"
  archive="$(cd "$(dirname "$2")" && pwd)/$(basename "$2")"
fi
cd "$(dirname "${BASH_SOURCE[0]}")/.."
main_sha="$(git -C "$baseline" rev-parse --verify HEAD)"
[[ "$main_sha" =~ ^[a-f0-9]{40}$ ]]
shopt -s nullglob
main_files=("$baseline"/migrations/[0-9][0-9][0-9][0-9]_*.sql)
test "${#main_files[@]}" -gt 0
# Fail closed if main advanced beyond this integration tree or a historical
# filename/blob has changed. Never apply a guessed migration baseline.
for file in "${main_files[@]}"; do
  cmp "$file" "migrations/${file##*/}"
done
printf 'pool_migration_main_baseline_sha=%s\n' "$main_sha"
upgrade=ccp_pool_upgrade_ci
fresh=ccp_pool_fresh_ci
restored=ccp_pool_restored_ci
psql_ci() { psql -X --set=ON_ERROR_STOP=1 "$@"; }
test "$(psql_ci -d postgres -Atc "SELECT count(*) FROM pg_catalog.pg_database WHERE datname IN ('$upgrade','$fresh','$restored')")" = 0
test "$(psql_ci -d postgres -Atc "SELECT count(*) FROM pg_catalog.pg_roles WHERE rolname IN ('ccp_pool_grant_owner','ccp_pool_grant_reader','ccp_pool_rehearsal_identity_ci','ccp_pool_rehearsal_reader_ci')")" = 0
dir="$(mktemp -d)"
upgrade_created=0
fresh_created=0
restored_created=0
roles_created=0
logins_created=0
cleanup() {
  local rc=$?
  trap - EXIT
  if (( restored_created )); then dropdb --force "$restored" || rc=1; fi
  if (( fresh_created )); then dropdb --force "$fresh" || rc=1; fi
  if (( upgrade_created )); then dropdb --force "$upgrade" || rc=1; fi
  if (( logins_created )); then
    psql_ci -d postgres -c 'DROP ROLE ccp_pool_rehearsal_identity_ci, ccp_pool_rehearsal_reader_ci' || rc=1
  fi
  if (( roles_created )); then
    psql_ci -d postgres -c 'DROP ROLE ccp_pool_grant_reader, ccp_pool_grant_owner' || rc=1
  fi
  rm -rf "$dir" || rc=1
  exit "$rc"
}
trap cleanup EXIT
if [[ -n "$archive" ]]; then
  revision="$(git rev-parse --verify HEAD)"
  root="ccp-candidate-$revision-linux-$(go env GOARCH)"
  test "$(basename "$archive")" = "$root.tar.gz"
  test -f "$archive.sha256" && test ! -L "$archive.sha256"
  (cd "$(dirname "$archive")" && sha256sum -c "$root.tar.gz.sha256")
  tar -xzf "$archive" -C "$dir"
  bundle="$dir/$root"
  (cd "$bundle" && sha256sum -c SHA256SUMS)
  grep -Fx "source_sha=$revision" "$bundle/BUILD-INFO.txt"
  grep -Fx 'production=false' "$bundle/BUILD-INFO.txt"
  test ! -e "$bundle/migrations/candidates"
  numbered=(migrations/[0-9][0-9][0-9][0-9]_*.sql)
  test "$(find "$bundle/migrations" -maxdepth 1 -type f | wc -l)" -eq "${#numbered[@]}"
  for file in "${numbered[@]}"; do
    cmp "$file" "$bundle/migrations/${file##*/}"
  done
  for binary in migrate compute-control-panel; do
    test -f "$bundle/bin/$binary" && test ! -L "$bundle/bin/$binary"
    expected="$binary candidate-$revision (commit $revision, built $(date -u -d "@$(git show -s --format=%ct "$revision")" '+%Y-%m-%dT%H:%M:%SZ'))"
    test "$(env DATABASE_URL=not-used LISTEN_ADDR=invalid "$bundle/bin/$binary" --version)" = "$expected"
    install -m 0700 "$bundle/bin/$binary" "$dir/$binary"
  done
fi
createdb "$upgrade"
upgrade_created=1
createdb "$fresh"
fresh_created=1
mkdir "$dir/migrations"
if [[ -n "$archive" ]]; then
  cp "$bundle"/migrations/[0-9][0-9][0-9][0-9]_*.sql "$dir/migrations/"
else
  cp migrations/[0-9][0-9][0-9][0-9]_*.sql "$dir/migrations/"
  go build -o "$dir/migrate" ./cmd/migrate
fi
run_migrate() {
  DATABASE_URL="postgres://postgres:$PGPASSWORD@127.0.0.1:5432/$1?sslmode=disable" \
    MIGRATIONS_DIR="$2" "$dir/migrate"
}
ledger() {
  psql_ci -d "$1" -Atc 'SELECT version,name,checksum,applied_at FROM public.schema_migrations ORDER BY version'
}
lineage() {
  psql_ci -d "$1" -Atc 'SELECT version,name,checksum FROM public.schema_migrations ORDER BY version'
}
require_pool_functions() {
  test "$(psql_ci -d "$1" -Atc "SELECT count(*) FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_roles r ON r.oid=p.proowner JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname='public' AND p.proname IN ('compute_pool_read_authority','compute_pool_source_authority','compute_pool_host_routes') AND r.rolname='ccp_pool_grant_owner' AND p.prosecdef")" = 3
}
# First install exactly the observed main migrations, then upgrade to all
# numbered migrations already in the stacked candidate.
run_migrate "$upgrade" "$baseline/migrations"
ledger "$upgrade" > "$dir/main-before"
main_last="$(psql_ci -d "$upgrade" -Atc 'SELECT max(version) FROM public.schema_migrations')"
test "$main_last" -eq "${#main_files[@]}"
run_migrate "$upgrade" "$dir/migrations"
ledger "$upgrade" > "$dir/before"
head -n "$main_last" "$dir/before" > "$dir/main-after"
cmp "$dir/main-before" "$dir/main-after"
last="$(psql_ci -d "$upgrade" -Atc 'SELECT max(version) FROM public.schema_migrations')"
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
if run_migrate "$upgrade" "$dir/migrations" > "$dir/failure" 2>&1; then
  echo 'missing role upgrade unexpectedly succeeded' >&2; exit 1
fi
grep -F 'pool role preflight: restricted roles missing or unsafe' "$dir/failure"
ledger "$upgrade" > "$dir/failed"
cmp "$dir/before" "$dir/failed"
test "$(psql_ci -d "$upgrade" -Atc "SELECT to_regclass('public.compute_projects') IS NULL AND to_regclass('public.compute_pool_read_grants') IS NULL")" = t
psql_ci -d postgres --single-transaction -f migrations/candidates/compute_pool_roles.sql
roles_created=1
run_migrate "$upgrade" "$dir/migrations"
ledger "$upgrade" > "$dir/after"
head -n "$last" "$dir/after" > "$dir/history"
cmp "$dir/before" "$dir/history"
test "$(wc -l < "$dir/after")" -eq "$next"
sum="$(sha256sum "$dir/migrations/$candidate" | cut -d' ' -f1)"
test "$(psql_ci -d "$upgrade" -Atc "SELECT checksum FROM public.schema_migrations WHERE version=$next AND name='$candidate'")" = "$sum"
require_pool_functions "$upgrade"
run_migrate "$upgrade" "$dir/migrations"
ledger "$upgrade" > "$dir/replay"
cmp "$dir/after" "$dir/replay"
# Install the same bytes on an empty database and compare the full ledger,
# excluding only applied_at. Replaying either path must not rewrite history.
run_migrate "$fresh" "$dir/migrations"
require_pool_functions "$fresh"
lineage "$upgrade" > "$dir/upgrade-lineage"
lineage "$fresh" > "$dir/fresh-lineage"
cmp "$dir/upgrade-lineage" "$dir/fresh-lineage"
ledger "$fresh" > "$dir/fresh-before-replay"
run_migrate "$fresh" "$dir/migrations"
ledger "$fresh" > "$dir/fresh-after-replay"
cmp "$dir/fresh-before-replay" "$dir/fresh-after-replay"

# Check the actual compiled CLI against both full installed schemas. The
# login roles are CI-only; their database-local privileges are not part of
# numbered migrations and no production login is provisioned.
psql_ci -d postgres --single-transaction \
  -c "CREATE ROLE ccp_pool_rehearsal_identity_ci LOGIN PASSWORD 'pool-rehearsal-ci-only' NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS" \
  -c "CREATE ROLE ccp_pool_rehearsal_reader_ci LOGIN PASSWORD 'pool-rehearsal-ci-only' NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS" \
  -c "GRANT ccp_pool_grant_reader TO ccp_pool_rehearsal_reader_ci WITH INHERIT TRUE, SET FALSE"
logins_created=1
if [[ -z "$archive" ]]; then
  go build -o "$dir/compute-control-panel" ./cmd/compute-control-panel
fi
umask 077
for db in "$upgrade" "$fresh"; do
  psql_ci -d "$db" --single-transaction \
    -c 'GRANT USAGE ON SCHEMA public TO ccp_pool_rehearsal_identity_ci' \
    -c 'GRANT SELECT ON public.compute_service_identities,public.compute_service_project_grants TO ccp_pool_rehearsal_identity_ci'
done

# A schema-only restore could pass while losing all business data. Seed
# an actual identity and both active/revoked grants through the ordinary
# directory tables so the existing audit triggers generate their history.
psql_ci -d "$fresh" --single-transaction -f - <<'SQL'
INSERT INTO public.compute_service_identities(spiffe_id,tenant_id,service_name)
VALUES ('spiffe://ccp-ci.example/restore/reader','restore-ci','restore-reader');
INSERT INTO public.compute_service_project_grants(spiffe_id,tenant_id,project_id,granted_by)
VALUES ('spiffe://ccp-ci.example/restore/reader','restore-ci','active-project','restore-ci'),
       ('spiffe://ccp-ci.example/restore/reader','restore-ci','revoked-project','restore-ci');
UPDATE public.compute_service_project_grants SET status='REVOKED', updated_at=clock_timestamp()
WHERE spiffe_id='spiffe://ccp-ci.example/restore/reader' AND project_id='revoked-project';
SQL

identity_snapshot() {
  # Compare every field (including timestamps and audit before/after images),
  # not just a count. Fixed sorting and UTC give a stable representation.
  PGOPTIONS='-c timezone=UTC' psql_ci -d "$1" -At <<'SQL'
SELECT to_jsonb(i) FROM public.compute_service_identities i ORDER BY spiffe_id;
SELECT to_jsonb(g) FROM public.compute_service_project_grants g ORDER BY spiffe_id,project_id;
SELECT to_jsonb(a) FROM public.compute_identity_directory_audit a ORDER BY event_id;
SELECT last_value,is_called FROM public.compute_identity_directory_audit_event_id_seq;
SQL
}

require_identity_fixture() {
  local db="$1" status
  test "$(psql_ci -d "$db" -Atc "SELECT count(*) FROM public.compute_service_identities WHERE spiffe_id='spiffe://ccp-ci.example/restore/reader' AND status='ACTIVE'")" = 1
  test "$(psql_ci -d "$db" -Atc "SELECT count(*) FROM public.compute_identity_directory_audit WHERE spiffe_id='spiffe://ccp-ci.example/restore/reader'")" = 4
  test "$(psql_ci -d "$db" -Atc "SELECT count(*) FROM public.compute_identity_directory_audit WHERE action='UPDATE' AND project_id='revoked-project' AND before_state->>'status'='ACTIVE' AND after_state->>'status'='REVOKED'")" = 1
  # Real login, not a superuser impersonating it. Verify readable authorization
  # state and a write denial with SQLSTATE 42501, not a connection failure.
  status="$(PGPASSWORD=pool-rehearsal-ci-only psql_ci -U ccp_pool_rehearsal_identity_ci -d "$db" -Atc "SELECT g.status FROM public.compute_service_project_grants g JOIN public.compute_service_identities i USING (spiffe_id,tenant_id) WHERE i.service_name='restore-reader' AND i.status='ACTIVE' ORDER BY g.project_id")"
  test "$status" = "$(printf 'ACTIVE\nREVOKED')"
  if PGPASSWORD=pool-rehearsal-ci-only psql_ci -U ccp_pool_rehearsal_identity_ci -d "$db" --set=VERBOSITY=verbose \
    -c "BEGIN; UPDATE public.compute_service_project_grants SET status='ACTIVE' WHERE project_id='revoked-project'; ROLLBACK;" > "$dir/identity-write-denied" 2>&1; then
    echo 'identity reader unexpectedly permitted a grant write' >&2; exit 1
  fi
  grep -q '42501:' "$dir/identity-write-denied"
}
require_identity_fixture "$fresh"
identity_snapshot "$fresh" > "$dir/backup-identity"

# Restore the real migrated database into a third disposable database.
# Cluster roles are already provisioned in this rehearsal; do not discard
# ownership or ACLs. This is not a cross-cluster role recovery test.
server_version="$(psql_ci -d postgres -Atc 'SHOW server_version_num')"
printf 'pool_restore_server_version=%s\n' "$server_version"
test "$server_version" -ge 160000
test "$server_version" -lt 170000
dump_tool=(pg_dump)
restore_tool=(pg_restore)
service_container="${CCP_POOL_REHEARSAL_POSTGRES_CONTAINER:-}"
if [[ -n "$service_container" ]]; then
  # Use the exact workflow service, not a guessed container or runner PATH.
  [[ "$service_container" =~ ^[0-9a-f]{64}$ ]]
  service_exec=(docker exec -i -e PGPASSWORD "$service_container")
  host_system="$(psql_ci -d postgres -Atc 'SELECT system_identifier FROM pg_control_system()')"
  service_system="$("${service_exec[@]}" psql -X -h 127.0.0.1 -U postgres -d postgres -Atc 'SELECT system_identifier FROM pg_control_system()')"
  test -n "$host_system" && test "$host_system" = "$service_system"
  dump_tool=("${service_exec[@]}" pg_dump)
  restore_tool=("${service_exec[@]}" pg_restore)
elif [[ "${GITHUB_ACTIONS:-}" == true ]]; then
  echo 'pool restore requires exact PostgreSQL service container in hosted CI' >&2
  exit 1
elif [[ -x /usr/lib/postgresql/16/bin/pg_dump && -x /usr/lib/postgresql/16/bin/pg_restore ]]; then
  dump_tool=(/usr/lib/postgresql/16/bin/pg_dump)
  restore_tool=(/usr/lib/postgresql/16/bin/pg_restore)
fi
dump_version="$("${dump_tool[@]}" --version)"
restore_version="$("${restore_tool[@]}" --version)"
printf 'pool_restore_dump_client=%s\npool_restore_restore_client=%s\n' "$dump_version" "$restore_version"
if [[ "$dump_version" != 'pg_dump (PostgreSQL) 16.'* || "$restore_version" != 'pg_restore (PostgreSQL) 16.'* ]]; then
  echo 'pool restore requires PostgreSQL 16 dump and restore clients' >&2
  exit 1
fi
"${dump_tool[@]}" --host=127.0.0.1 --port=5432 --username=postgres --format=custom "$fresh" > "$dir/fresh.dump"
test -s "$dir/fresh.dump"
createdb --template=template0 "$restored"
restored_created=1
"${restore_tool[@]}" --host=127.0.0.1 --port=5432 --username=postgres --exit-on-error --single-transaction --dbname="$restored" < "$dir/fresh.dump"
require_pool_functions "$restored"
ledger "$fresh" > "$dir/backup-ledger"
ledger "$restored" > "$dir/restored-ledger"
cmp "$dir/backup-ledger" "$dir/restored-ledger"
run_migrate "$restored" "$dir/migrations"
ledger "$restored" > "$dir/restored-replay"
cmp "$dir/restored-ledger" "$dir/restored-replay"
require_identity_fixture "$restored"
identity_snapshot "$restored" > "$dir/restored-identity"
cmp "$dir/backup-identity" "$dir/restored-identity"
echo 'pool_backup_restore_data=PASS identity=preserved grants=active,revoked audit=preserved sequence=preserved restricted_write=denied production=false'

for db in "$upgrade" "$fresh" "$restored"; do
  printf 'postgres://ccp_pool_rehearsal_identity_ci:pool-rehearsal-ci-only@127.0.0.1:5432/%s?sslmode=disable\n' "$db" > "$dir/identity.dsn"
  printf 'postgres://ccp_pool_rehearsal_reader_ci:pool-rehearsal-ci-only@127.0.0.1:5432/%s?sslmode=disable\n' "$db" > "$dir/reader.dsn"
  (
    cd "$dir"
    export CCP_POOL_IDENTITY_DSN_FILE="$dir/identity.dsn" CCP_POOL_READER_DSN_FILE="$dir/reader.dsn"
    export CCP_POOL_IDENTITY_LOGIN=ccp_pool_rehearsal_identity_ci CCP_POOL_READER_LOGIN=ccp_pool_rehearsal_reader_ci
    export CCP_POOL_DATABASE="$db" CCP_POOL_HOST_ROUTES=required
    LISTEN_ADDR=invalid ./compute-control-panel --check-pool-database | tee "$db.check"
    grep -Fx 'pool_database_preflight=PASS mode=read-only host_routes=required listener=false' "$db.check"
  )
done
echo 'pool_backup_restore=PASS postgres=real format=custom ledger=preserved replay=noop pool_preflight=passed roles=existing candidate_sql=source_only production=false'
echo 'pool_full_install_cli=PASS postgres=real paths=upgrade,fresh host_routes=required listener=none production=false'
printf '\n-- intentional rehearsal checksum drift\n' >> "$dir/migrations/$candidate"
if run_migrate "$upgrade" "$dir/migrations" > "$dir/drift" 2>&1; then
  echo 'checksum drift unexpectedly accepted' >&2; exit 1
fi
grep -F 'applied migration checksum differs from file' "$dir/drift"
ledger "$upgrade" > "$dir/drift-ledger"
cmp "$dir/after" "$dir/drift-ledger"
echo 'pool_migration_rehearsal=PASS postgres=real runner=existing current_main=verified fresh=verified rollback=verified history=preserved replay=noop checksum_drift=denied host_routes=installed production=false'

if [[ -n "$archive" ]]; then
  printf 'pool_bundle_install=PASS source_sha=%s postgres=real paths=upgrade,fresh migrations=archive candidate_sql=source_only listener=none production=false\n' "$revision"
fi

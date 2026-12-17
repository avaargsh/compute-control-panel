#!/usr/bin/env bash
# Reproduces the disposable PostgreSQL steps of .github/workflows/go.yml job
# verify: postgres:16-alpine, the dedicated role-provisioning step, two migrate
# runs, migrations/tests/0001_compute_core_constraints.sql, the race suite, and
# the SIGKILL recovery repeat. psql runs inside the container via docker exec,
# so a host psql client is not required.
#
# Passing this script does not show a live Provider, a mounted production HTTP
# API, Kueue placement, DRA release, or a physical GPU.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: bash scripts/local-postgres-validate.sh [--skip-race]

Starts a disposable postgres:16-alpine container and runs the PostgreSQL steps
of the verify job. Requires a local Unix Docker socket. Removes only the
container this process created.

  --skip-race    Skip "go test -race -count=1 ./...". The SIGKILL repeat still runs.
                 CCP_PG_SKIP_RACE=1 is the same switch.

Environment:
  CCP_PG_CONTAINER       Container name (default ccp-postgres-local-validate).
                         If that name already exists, the script exits and does
                         not reuse or delete it.
  CCP_PG_PORT            Host port on 127.0.0.1 only (default 55432).
  CCP_PG_READY_TIMEOUT   Seconds to wait for pg_isready (default 60).
  CCP_PG_KEEP            Set to 1 to leave the container running.
  CCP_PG_SKIP_RACE       Set to 1 to skip the full race suite.
EOF
}

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

container="${CCP_PG_CONTAINER:-ccp-postgres-local-validate}"
port="${CCP_PG_PORT:-55432}"
ready_timeout="${CCP_PG_READY_TIMEOUT:-60}"
image=postgres:16-alpine
pg_user=postgres
pg_password=compute-ci
pg_db=postgres
constraint_sql="migrations/tests/0001_compute_core_constraints.sql"

keep=0
case "${CCP_PG_KEEP:-0}" in
  0|1) keep="${CCP_PG_KEEP:-0}" ;;
  *)
    echo "local-postgres-validate: CCP_PG_KEEP must be 0 or 1." >&2
    exit 2
    ;;
esac

skip_race=0
case "${CCP_PG_SKIP_RACE:-0}" in
  0|1) skip_race="${CCP_PG_SKIP_RACE:-0}" ;;
  *)
    echo "local-postgres-validate: CCP_PG_SKIP_RACE must be 0 or 1." >&2
    exit 2
    ;;
esac

while [[ $# -gt 0 ]]; do
  case "$1" in
    --skip-race)
      skip_race=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "local-postgres-validate: unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [[ ! "$container" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]*$ ]]; then
  echo "local-postgres-validate: CCP_PG_CONTAINER is not a Docker container name: ${container}" >&2
  exit 2
fi
if [[ ! "$port" =~ ^[0-9]+$ ]] || (( 10#$port < 1 || 10#$port > 65535 )); then
  echo "local-postgres-validate: CCP_PG_PORT must be a TCP port from 1 to 65535." >&2
  exit 2
fi
if [[ ! "$ready_timeout" =~ ^[0-9]+$ ]] || (( 10#$ready_timeout < 1 )); then
  echo "local-postgres-validate: CCP_PG_READY_TIMEOUT must be a positive number of seconds." >&2
  exit 2
fi

if ! command -v docker >/dev/null 2>&1; then
  echo "local-postgres-validate: docker is not on PATH." >&2
  echo "Install Docker. This script starts a disposable ${image} container and does not install Docker for you." >&2
  exit 1
fi
# Resolve Docker's selected endpoint using local context metadata only. A
# remote context is not a local validation environment even if it publishes
# the container on 127.0.0.1 (that would be the remote host's loopback).
if [[ -n "${DOCKER_CONTEXT:-}" || -z "${DOCKER_HOST:-}" ]]; then
  context="$(docker context show)"
  endpoint="$(docker context inspect "$context" --format '{{(index .Endpoints "docker").Host}}')"
else
  endpoint="$DOCKER_HOST"
fi
case "$endpoint" in
  unix:///?*) ;;
  *)
    echo "local-postgres-validate: requires a local Unix Docker socket." >&2
    exit 1
    ;;
esac
unset DOCKER_HOST DOCKER_CONTEXT
local_docker() {
  docker --host "$endpoint" "$@"
}

if ! local_docker info >/dev/null 2>&1; then
  echo "local-postgres-validate: the Docker daemon is not reachable." >&2
  echo "Start Docker and retry. This script does not start the daemon." >&2
  exit 1
fi
if ! command -v go >/dev/null 2>&1; then
  echo "local-postgres-validate: go is not on PATH." >&2
  echo "Install Go 1.27.x. This script sets GOTOOLCHAIN=local and will not download a toolchain." >&2
  exit 1
fi
export GOTOOLCHAIN=local
go_version="$(go env GOVERSION)"
if [[ ! "$go_version" =~ ^go1\.([0-9]+)\. ]]; then
  echo "local-postgres-validate: unrecognized Go version from GOTOOLCHAIN=local: ${go_version}" >&2
  exit 1
fi
if (( BASH_REMATCH[1] < 27 )); then
  echo "local-postgres-validate: Go 1.27.0 or newer is required; GOTOOLCHAIN=local reports ${go_version}." >&2
  echo "Install Go 1.27.x (the verify job uses 1.27.5). This script will not download a toolchain." >&2
  exit 1
fi
cc="${CC:-gcc}"
if ! command -v "$cc" >/dev/null 2>&1; then
  echo "local-postgres-validate: C compiler '${cc}' was not found. go test -race needs cgo." >&2
  exit 1
fi
if [[ "${CGO_ENABLED:-1}" == 0 ]]; then
  echo "local-postgres-validate: CGO_ENABLED=0 cannot run go test -race. Unset it and retry." >&2
  exit 1
fi
if [[ ! -f "$constraint_sql" ]]; then
  echo "local-postgres-validate: missing ${constraint_sql}." >&2
  echo "Run the script from a checkout of this repository." >&2
  exit 1
fi

cid=""
created=0
on_exit() {
  local status=$?
  if [[ "$created" == 1 && "$keep" != 1 && -n "$cid" ]]; then
    if local_docker rm -f "$cid"; then
      echo "removed disposable container ${cid}"
    else
      echo "local-postgres-validate: failed to remove container ${cid}" >&2
    fi
  elif [[ "$created" == 1 && "$keep" == 1 ]]; then
    echo "CCP_PG_KEEP=1; left container ${container} (${cid}) running on 127.0.0.1:${port}"
  fi
  exit "$status"
}
trap on_exit EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if local_docker container inspect "$container" >/dev/null 2>&1; then
  echo "local-postgres-validate: container '${container}' already exists." >&2
  echo "This script does not reuse or delete a container it did not create." >&2
  echo "Remove it yourself, or set CCP_PG_CONTAINER to a different name." >&2
  exit 1
fi
if timeout 1 bash -c "echo >/dev/tcp/127.0.0.1/${port}" >/dev/null 2>&1; then
  echo "local-postgres-validate: 127.0.0.1:${port} is already accepting connections." >&2
  echo "Set CCP_PG_PORT to a free port. The default is 55432 so a local PostgreSQL on 5432 is left alone." >&2
  exit 1
fi

echo "go: $(go version) (GOTOOLCHAIN=local, ${go_version})"
echo "image: ${image}"
echo "container: ${container}"
echo "publish: 127.0.0.1:${port}->5432"
echo "psql: docker exec inside ${image} (no host psql client)"
if [[ "$skip_race" == 1 ]]; then
  echo "mode: quick (--skip-race); SIGKILL repeat still runs"
else
  echo "mode: full"
fi

echo "starting disposable container"
cid="$(local_docker run -d --name "$container" \
  -e POSTGRES_PASSWORD="$pg_password" \
  -e POSTGRES_USER="$pg_user" \
  -e POSTGRES_DB="$pg_db" \
  -p "127.0.0.1:${port}:5432" \
  "$image")"
created=1
echo "started ${container} id=${cid}"

psql_exec() {
  local_docker exec -e PGPASSWORD="$pg_password" "$cid" \
    psql --username="$pg_user" --dbname="$pg_db" --set=ON_ERROR_STOP=1 \
    "$@"
}

psql_file() {
  local file=$1
  local_docker exec -i -e PGPASSWORD="$pg_password" "$cid" \
    psql --username="$pg_user" --dbname="$pg_db" --set=ON_ERROR_STOP=1 --file=- \
    <"$file"
}

echo "waiting up to ${ready_timeout}s for pg_isready"
ready=0
deadline=$((SECONDS + 10#$ready_timeout))
while (( SECONDS < deadline )); do
  if local_docker exec "$cid" pg_isready -U "$pg_user" -d "$pg_db"; then
    ready=1
    break
  fi
  sleep 1
done
if (( ready != 1 )); then
  echo "local-postgres-validate: PostgreSQL was not ready after ${ready_timeout}s." >&2
  exit 1
fi

server_bin="$(local_docker exec "$cid" postgres --version)"
echo "$server_bin"
case "$server_bin" in
  *"PostgreSQL) 16."*) ;;
  *)
    echo "local-postgres-validate: expected PostgreSQL 16 from ${image}, got: ${server_bin}" >&2
    exit 1
    ;;
esac
server_version="$(psql_exec --tuples-only --no-align --command='SHOW server_version;')"
server_version="${server_version//[[:space:]]/}"
echo "server_version=${server_version}"
case "$server_version" in
  16.*) ;;
  *)
    echo "local-postgres-validate: expected server_version 16.x, got: ${server_version}" >&2
    exit 1
    ;;
esac

echo "provisioning verify-job roles"
# Statements copied from the verify job step
# "Provision dedicated database roles in disposable CI database".
# tests/localpostgres checks these strings against that step.
psql_exec \
  --command="CREATE ROLE ccp_provider_audit_owner NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS" \
  --command="CREATE ROLE ccp_host_identity_guard_owner NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS" \
  --command="CREATE ROLE ccp_host_session_guard_owner NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS" \
  --command="CREATE ROLE ccp_host_session_writer LOGIN PASSWORD 'host-session-ci-only' NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS" \
  --command="CREATE ROLE ccp_kueue_job_binding LOGIN PASSWORD 'kueue-binding-ci-only' NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS" \
  --command="CREATE ROLE ccp_dra_receipt_ingest LOGIN PASSWORD 'dra-ingest-ci-only' NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS"

export DATABASE_URL="postgres://${pg_user}:${pg_password}@127.0.0.1:${port}/${pg_db}?sslmode=disable"
unset MIGRATIONS_DIR
echo "DATABASE_URL set for 127.0.0.1:${port}/${pg_db} (sslmode=disable)"

echo "migrate (first run)"
go run ./cmd/migrate
echo "migrate (second run, idempotency)"
go run ./cmd/migrate

echo "checking schema constraints (${constraint_sql})"
psql_file "$root/$constraint_sql"

if [[ "$skip_race" == 1 ]]; then
  echo "skipping go test -race -count=1 ./..."
else
  echo "go test -race -count=1 ./..."
  go test -race -count=1 ./...
fi

echo "SIGKILL recovery repeatability"
go test -race -count=3 -run '^TestSIGKILLRecoveryLeaseIsFencedBeforeInspection$' ./internal/recovery

echo "local-postgres-validate: PASS"

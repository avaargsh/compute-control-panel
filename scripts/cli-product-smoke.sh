#!/usr/bin/env bash
# Run only in an isolated checkout. This creates repository-local bin/.
set -euo pipefail
cd "$(dirname "$0")/.."

if [[ -e bin || -L bin ]]; then
  echo 'CLI product smoke requires a clean checkout without bin/' >&2
  exit 1
fi
run_dir="$(mktemp -d)"
service_pid=
cleanup() {
  if [[ -n "$service_pid" ]]; then
    kill -KILL "$service_pid" 2>/dev/null || true
    wait "$service_pid" 2>/dev/null || true
  fi
  rm -rf -- "$run_dir"
  make clean
}
trap cleanup EXIT
revision="$(git rev-parse --verify HEAD)"
export GOTOOLCHAIN=auto
export SOURCE_DATE_EPOCH=invalid
if make build VERSION=ci-product; then
  echo 'invalid SOURCE_DATE_EPOCH unexpectedly accepted' >&2
  exit 1
fi
test ! -e bin
export SOURCE_DATE_EPOCH=0
make build VERSION=ci-product GOTOOLCHAIN=auto

for binary in ccp-demo ccp-console compute-control-panel migrate kueue-observe; do
  expected="$binary ci-product (commit $revision, built 1970-01-01T00:00:00Z)"
  for flag in -version --version; do
    actual="$(env DATABASE_URL=not-used LISTEN_ADDR=invalid MIGRATIONS_DIR=/nonexistent "bin/$binary" "$flag")"
    if [[ "$actual" != "$expected" ]]; then
      printf 'unexpected %s version: %s\n' "$binary" "$actual" >&2
      exit 1
    fi
  done
done

# Live Console is now part of the local install, but requires credentials.
bin/ccp-console --help 2>&1 | grep -F 'validate local configuration without listening or contacting Kubernetes'
status=0
output="$(bin/ccp-console -check-config -admin-bcrypt-file "$run_dir/missing-verifier" 2>&1)" || status=$?
test "$status" -eq 1
grep -F 'console bcrypt verifier unavailable' <<<"$output"
if grep -F 'console HTTPS listener bound' <<<"$output"; then exit 1; fi
printf '%s\n' 'installed_live_console_cli=PASS metadata=verified missing_config=denied listener=none'

env DATABASE_URL=not-used MIGRATIONS_DIR=/nonexistent bin/migrate --help | grep -F 'Usage: migrate'
status=0
output="$(env DATABASE_URL=not-used MIGRATIONS_DIR=/nonexistent bin/migrate --dry-run 2>&1)" || status=$?
test "$status" -eq 2
grep -F 'does not accept arguments' <<<"$output"
if grep -E 'load migrations|open database|apply migrations' <<<"$output"; then
  echo 'unsupported CLI arguments reached migration processing' >&2
  exit 1
fi
# Exercise the same binary and free-port invocation documented for users.
# Run outside the source checkout with no usable database configured.
binary="$PWD/bin/compute-control-panel"
(
  cd "$run_dir"
  exec env LISTEN_ADDR=127.0.0.1:0 DATABASE_URL=not-used "$binary"
) >"$run_dir/control-plane.log" 2>&1 &
service_pid=$!
report_failure() {
  printf '%s\n' "$1" >&2
  cat "$run_dir/control-plane.log" >&2
  exit 1
}
addr=
for ((attempt=0; attempt<50; attempt++)); do
  addr="$(sed -nE 's/.*control plane listening.* addr=(127\.0\.0\.1:[1-9][0-9]*).*/\1/p' "$run_dir/control-plane.log")"
  [[ -z "$addr" ]] || break
  kill -0 "$service_pid" 2>/dev/null || report_failure 'installed service exited before listening'
  sleep 0.1
done
[[ "$addr" =~ ^127\.0\.0\.1:[1-9][0-9]*$ ]] || report_failure 'installed service did not report a loopback address'
http=(curl --noproxy '*' --silent --show-error --max-time 3)
base="http://$addr"
[[ "$("${http[@]}" --fail "$base/livez")" == ok ]]
[[ "$("${http[@]}" --fail "$base/readyz")" == ready ]]
"${http[@]}" --fail "$base/api/v1/meta" |
  jq -e '. == {"service":"compute-control-panel","api_version":"v1"}' >/dev/null
[[ "$("${http[@]}" -o /dev/null -w '%{http_code}' "$base/api/v1/observations")" == 404 ]]
[[ "$("${http[@]}" -o /dev/null -w '%{http_code}' "$base/api/v1/compute-pool")" == 404 ]]
[[ "$("${http[@]}" -o /dev/null -w '%{http_code}' -X POST "$base/api/v1/meta")" == 405 ]]

kill -TERM "$service_pid"
for ((attempt=0; attempt<200; attempt++)); do
  kill -0 "$service_pid" 2>/dev/null || break
  sleep 0.1
done
if kill -0 "$service_pid" 2>/dev/null; then
  report_failure 'installed service did not stop after SIGTERM'
fi
wait "$service_pid" || report_failure 'installed service returned a nonzero shutdown status'
service_pid=
printf '%s\n' 'installed_control_plane_smoke=PASS'

printf 'verified_cli_product_source_sha=%s\n' "$revision"

#!/usr/bin/env bash
# Offline command-routing regression; fake Docker cannot contact a daemon.
set -euo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf -- "$tmp"' EXIT
mkdir "$tmp/bin"
cat >"$tmp/bin/docker" <<'FAKE'
#!/usr/bin/env bash
set -eu
printf 'host_env=%s context_env=%s args=%s\n' "${DOCKER_HOST-unset}" "${DOCKER_CONTEXT-unset}" "$*" >>"$FAKE_LOG"
if [[ "$*" == "context show" ]]; then
  echo selected-context
  exit 0
fi
if [[ "${1:-}" == context && "${2:-}" == inspect ]]; then
  [[ "${FAKE_CONTEXT_MISSING:-0}" != 1 ]] || exit 4
  printf '%s\n' "$FAKE_ENDPOINT"
  exit 0
fi
# Stop immediately at any attempted daemon operation, including info.
exit 9
FAKE
chmod +x "$tmp/bin/docker"
export PATH="$tmp/bin:$PATH" FAKE_LOG="$tmp/docker.log"
run_case() {
  : >"$FAKE_LOG"
  if bash "$root/scripts/local-postgres-validate.sh" >"$tmp/output" 2>&1; then
    echo "expected the validation script to stop" >&2
    exit 1
  fi
}
assert_no_daemon() {
  if grep -Eq 'args=(--host |info|run|exec|container |rm )' "$FAKE_LOG"; then
    cat "$FAKE_LOG" >&2
    echo "Docker daemon command escaped endpoint validation" >&2
    exit 1
  fi
}
# A directly configured TCP endpoint must not even receive docker info.
export DOCKER_HOST=tcp://192.0.2.1:2375 DOCKER_CONTEXT= FAKE_ENDPOINT= FAKE_CONTEXT_MISSING=0
run_case
assert_no_daemon
grep -Fq 'requires a local Unix Docker socket' "$tmp/output"
# An explicitly selected context takes precedence over DOCKER_HOST.
export DOCKER_HOST=unix:///tmp/local-test.sock DOCKER_CONTEXT=remote FAKE_ENDPOINT=ssh://test.invalid
run_case
assert_no_daemon
grep -Fq 'requires a local Unix Docker socket' "$tmp/output"
# A missing context endpoint cannot fall back to the default engine.
export FAKE_CONTEXT_MISSING=1
run_case
assert_no_daemon
export FAKE_CONTEXT_MISSING=0
# Both local selection paths must pin --host and unset context/host overrides.
export DOCKER_HOST=unix:///tmp/local-test.sock DOCKER_CONTEXT= FAKE_ENDPOINT=
run_case
grep -Fxq 'host_env=unset context_env=unset args=--host unix:///tmp/local-test.sock info' "$FAKE_LOG"
grep -Fq 'Docker daemon is not reachable' "$tmp/output"
export DOCKER_HOST=tcp://192.0.2.1:2375 DOCKER_CONTEXT=local FAKE_ENDPOINT=unix:///tmp/context-test.sock
run_case
grep -Fxq 'host_env=unset context_env=unset args=--host unix:///tmp/context-test.sock info' "$FAKE_LOG"
grep -Fq 'Docker daemon is not reachable' "$tmp/output"
echo 'CCP_LOCAL_POSTGRES_DOCKER_SCOPE_PASS remote_denied=2 context_failure=1 local_pinned=2 real_daemon=false'

#!/usr/bin/env bash
# Run only in an isolated checkout. This creates repository-local bin/.
set -euo pipefail
cd "$(dirname "$0")/.."

if [[ -e bin || -L bin ]]; then
  echo 'CLI product smoke requires a clean checkout without bin/' >&2
  exit 1
fi
trap 'make clean' EXIT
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

for binary in ccp-demo compute-control-panel migrate kueue-observe; do
  expected="$binary ci-product (commit $revision, built 1970-01-01T00:00:00Z)"
  for flag in -version --version; do
    actual="$(env DATABASE_URL=not-used LISTEN_ADDR=invalid MIGRATIONS_DIR=/nonexistent "bin/$binary" "$flag")"
    if [[ "$actual" != "$expected" ]]; then
      printf 'unexpected %s version: %s\n' "$binary" "$actual" >&2
      exit 1
    fi
  done
done

env DATABASE_URL=not-used MIGRATIONS_DIR=/nonexistent bin/migrate --help | grep -F 'Usage: migrate'
status=0
output="$(env DATABASE_URL=not-used MIGRATIONS_DIR=/nonexistent bin/migrate --dry-run 2>&1)" || status=$?
test "$status" -eq 2
grep -F 'does not accept arguments' <<<"$output"
if grep -E 'load migrations|open database|apply migrations' <<<"$output"; then
  echo 'unsupported CLI arguments reached migration processing' >&2
  exit 1
fi
printf 'verified_cli_product_source_sha=%s\n' "$revision"

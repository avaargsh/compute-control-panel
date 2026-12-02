#!/usr/bin/env bash
# Build an unsigned, local Linux candidate bundle from one clean Git revision.
# This neither publishes a release nor applies database migrations.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
revision="$(git rev-parse --verify HEAD)"
[[ "$revision" =~ ^[0-9a-f]{40}$ ]]
if [[ -n "$(git status --porcelain --untracked-files=all)" ]]; then
  echo 'candidate packaging requires a clean source checkout' >&2
  exit 1
fi
if [[ -e bin || -L bin ]]; then
  echo 'candidate packaging requires no existing bin/; use make clean first' >&2
  exit 1
fi
if [[ -L dist || ( -e dist && ! -d dist ) ]]; then
  echo 'candidate packaging requires a real dist/ directory' >&2
  exit 1
fi
export GOTOOLCHAIN=local GOWORK=off GOFLAGS='-mod=readonly -trimpath' CGO_ENABLED=0
os="$(go env GOOS)"
arch="$(go env GOARCH)"
if [[ "$os" != linux || "$os" != "$(go env GOHOSTOS)" || "$arch" != "$(go env GOHOSTARCH)" ]]; then
  echo 'candidate packaging requires a native Linux Go toolchain' >&2
  exit 1
fi
[[ "$arch" =~ ^[a-z0-9]+$ ]]
root="ccp-candidate-$revision-$os-$arch"
name="$root.tar.gz"
out="dist/$name"
if [[ -e "$out" || -L "$out" || -e "$out.sha256" || -L "$out.sha256" ]]; then
  echo 'candidate bundle already exists; refusing to overwrite' >&2
  exit 1
fi
export SOURCE_DATE_EPOCH="${SOURCE_DATE_EPOCH:-$(git show -s --format=%ct HEAD)}"
build_date="$(sh scripts/build-date.sh)"
version="candidate-$revision"
# Reuse the existing build target. Do not package a caller-supplied binary.
make build VERSION="$version" CGO_ENABLED=0 GOWORK=off GOFLAGS="$GOFLAGS" GOTOOLCHAIN=local
GOFLAGS= go mod verify
mkdir -p dist
work="$(mktemp -d dist/.candidate.XXXXXX)"
trap 'rm -rf -- "$work"' EXIT
payload="$work/$root"
mkdir -p "$payload/bin" "$payload/migrations"
binaries=(ccp-demo ccp-console compute-control-panel migrate kueue-observe)
for binary in "${binaries[@]}"; do
  test -f "bin/$binary" && test ! -L "bin/$binary"
  actual="$(env DATABASE_URL=not-used LISTEN_ADDR=invalid "bin/$binary" --version)"
  expected="$binary $version (commit $revision, built $build_date)"
  if [[ "$actual" != "$expected" ]]; then
    echo "candidate binary identity mismatch: $binary" >&2
    exit 1
  fi
  install -m 0755 "bin/$binary" "$payload/bin/$binary"
done
shopt -s nullglob
migrations=(migrations/[0-9][0-9][0-9][0-9]_*.sql)
test "${#migrations[@]}" -gt 0
for migration in "${migrations[@]}"; do
  test -f "$migration" && test ! -L "$migration"
  git ls-files --error-unmatch -- "$migration" >/dev/null
  install -m 0644 "$migration" "$payload/migrations/${migration##*/}"
done
install -m 0644 docs/operations/CANDIDATE-BUNDLE.md "$payload/README.md"
# Install the private, no-overwrite report saver alongside (not as one of)
# the five native binaries.
report_saver=scripts/save-gpu-observation.sh
test -f "$report_saver" && test ! -L "$report_saver"
git ls-files --error-unmatch -- "$report_saver" >/dev/null
install -D -m 0755 "$report_saver" "$payload/$report_saver"
# Include only the existing, explicitly selected preview instructions and
# their local security/demo references; do not copy the source tree.
for guide in docs/product/LIVE-CONSOLE-LOCAL-QUICKSTART.md \
  docs/product/DEMO-CONSOLE-QUICKSTART.md docs/security/CONSOLE-SESSION-V0.md; do
  test -f "$guide" && test ! -L "$guide"
  git ls-files --error-unmatch -- "$guide" >/dev/null
  install -D -m 0644 "$guide" "$payload/$guide"
done
# The optional native probe must be built on the authorized NVIDIA host
# against its official header/library. Ship only our reviewed source and
# guide, never the CPU fake driver, fixture header or a prebuilt driver helper.
for file in native/nvml_probe/main.c native/nvml_probe/README.md; do
  test -f "$file" && test ! -L "$file"
  git ls-files --error-unmatch -- "$file" >/dev/null
  install -D -m 0644 "$file" "$payload/$file"
done
{
  printf 'source_sha=%s\nversion=%s\nbuild_date=%s\nos=%s\narch=%s\n' \
    "$revision" "$version" "$build_date" "$os" "$arch"
  printf 'go_version=%s\n' "$(go env GOVERSION)"
  printf 'cgo_enabled=0\nnumbered_migrations=%s\nproduction=false\n' "${#migrations[@]}"
} > "$payload/BUILD-INFO.txt"
(
  cd "$payload"
  find . -type f ! -name SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > SHA256SUMS
  sha256sum -c SHA256SUMS
)
test -z "$(git status --porcelain --untracked-files=all)"
tar -C "$work" -czf "$work/$name" "$root"
(
  cd "$work"
  sha256sum "$name" > "$name.sha256"
)
# Hard-link validated regular files into dist without an overwrite race.
ln "$work/$name" "$out"
if ! ln "$work/$name.sha256" "$out.sha256"; then
  # The first link was created by this invocation, not preexisting output.
  rm -f -- "$out"
  exit 1
fi
printf 'candidate_bundle=PASS source_sha=%s os=%s arch=%s production=false\n' "$revision" "$os" "$arch"
printf '%s\n' "$out" "$out.sha256"

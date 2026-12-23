#!/usr/bin/env bash
# Unsigned opt-in local Linux preview; does not publish, deploy, or modify legacy bundles.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
[[ $# -eq 0 ]]
revision="$(git rev-parse --verify HEAD)"
[[ "$revision" =~ ^[0-9a-f]{40}$ ]]
[[ -z "$(git status --porcelain --untracked-files=all)" ]] || { echo 'React preview requires a clean source checkout' >&2; exit 1; }
for path in bin/react web/dist web/node_modules; do
  if [[ -L "$path" || ( -e "$path" && ! -d "$path" ) ]]; then
    echo "invalid preview build directory: $path" >&2; exit 1
  fi
done
test ! -e bin/react && test ! -e web/dist
[[ ! -L bin && ! -L dist && ( ! -e dist || -d dist ) ]]
export GOTOOLCHAIN=local GOWORK=off GOFLAGS='-mod=readonly -trimpath' CGO_ENABLED=0
os="$(go env GOOS)"; arch="$(go env GOARCH)"
[[ "$os" == linux && "$os" == "$(go env GOHOSTOS)" && "$arch" == "$(go env GOHOSTARCH)" && "$arch" =~ ^[a-z0-9]+$ ]]
version="react-preview-$revision"
root="ccp-$version-$os-$arch"
archive="$root.tar.gz"
[[ ! -e "dist/$archive" && ! -L "dist/$archive" && ! -e "dist/$archive.sha256" && ! -L "dist/$archive.sha256" ]]
export SOURCE_DATE_EPOCH="$(git show -s --format=%ct HEAD)"
build_date="$(sh scripts/build-date.sh)"
lock_digest="$(sha256sum web/package-lock.json | cut -d ' ' -f1)"
# Reinstall the exact lock, then build the selected binaries from source, never caller-supplied binaries.
(cd web && npm ci --no-audit --no-fund)
make build-react VERSION="$version"
GOFLAGS= go mod verify
mkdir -p dist
work="$(mktemp -d dist/.react-preview.XXXXXX)"
trap 'rm -rf -- "$work"' EXIT
payload="$work/$root"
mkdir -p "$payload/bin"
for binary in ccp-demo ccp-console; do
  test -f "bin/react/$binary" && test ! -L "bin/react/$binary"
  test "$(bin/react/"$binary" --version)" = "$binary $version (commit $revision, built $build_date)"
  install -m 0755 "bin/react/$binary" "$payload/bin/$binary"
done
for file in LICENSE NOTICE docs/operations/REACT-PREVIEW-BUNDLE.md; do
  test -f "$file" && test ! -L "$file" && test -s "$file"
  git ls-files --error-unmatch -- "$file" >/dev/null
done
install -m 0644 LICENSE NOTICE "$payload/"
install -m 0644 docs/operations/REACT-PREVIEW-BUNDLE.md "$payload/README.md"
{
  printf 'source_sha=%s\nversion=%s\nbuild_date=%s\nos=%s\narch=%s\n' "$revision" "$version" "$build_date" "$os" "$arch"
  printf 'go_version=%s\nnode_version=%s\nnpm_version=%s\nnpm_lock_sha256=%s\ncgo_enabled=0\nproduction=false\nlegal_approval=false\n' "$(go env GOVERSION)" "$(node -v)" "$(npm -v)" "$lock_digest"
} > "$payload/BUILD-INFO.txt"
python3 -B scripts/collect-release-licenses.py --react-preview --bin-dir "$payload/bin" --output "$payload/THIRD-PARTY-GO-LICENSES.txt"
python3 -B scripts/collect-react-preview.py --payload "$payload" --source "$revision"
(cd "$payload"; find . -type f ! -name SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > SHA256SUMS; sha256sum -c SHA256SUMS)
test -z "$(git status --porcelain --untracked-files=all)"
test "$lock_digest" = "$(sha256sum web/package-lock.json | cut -d ' ' -f1)"
tar -C "$work" -czf "$work/$archive" "$root"
(cd "$work"; sha256sum "$archive" > "$archive.sha256")
ln "$work/$archive" "dist/$archive"
if ! ln "$work/$archive.sha256" "dist/$archive.sha256"; then
  rm -f -- "dist/$archive"; exit 1
fi
printf 'react_preview_bundle=PASS source_sha=%s os=%s arch=%s production=false\n' "$revision" "$os" "$arch"
printf '%s\n' "dist/$archive" "dist/$archive.sha256"

#!/usr/bin/env bash
# Construct an unsigned local Linux/amd64 image from an independently verified
# preview archive. Never resolve dependencies, pull bases, or publish images.
set -euo pipefail
test "$#" = 4 || { echo "usage: $0 ARCHIVE SOURCE_SHA ARCHIVE_SHA256 OUTPUT_DIR" >&2; exit 2; }
repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
archive="$1"
revision="$2"
digest="$3"
out="$4"
[[ "$revision" =~ ^[0-9a-f]{40}$ && "$digest" =~ ^[0-9a-f]{64}$ ]]
root="ccp-react-preview-$revision-linux-amd64"
test "$(basename "$archive")" = "$root.tar.gz"
test -d "$out" && test ! -L "$out"
out="$(cd "$out" && pwd)"
name="ccp-react-container-$revision-linux-amd64.tar.gz"
for path in "$out/$name" "$out/$name.sha256"; do
  test ! -e "$path" && test ! -L "$path"
done
tmp="$(mktemp -d "$out/.react-container.XXXXXX")"
trap 'rm -rf -- "$tmp"' EXIT
python3 -B "$repo/scripts/verify-react-preview.py" "$archive" --expect-source "$revision" --expect-digest "$digest" --extract-to "$tmp"
payload="$tmp/$root"
(cd "$payload" && sha256sum -c SHA256SUMS)
# The verifier deliberately creates a private extraction root. Only the
# already verified, non-secret payload becomes accessible inside the image.
chmod 0755 "$payload" "$payload/bin"
image="ccp-react-preview:$revision"
if docker image inspect "$image" >/dev/null 2>&1; then
  echo "refusing existing local image tag: $image" >&2
  exit 1
fi
docker build --platform linux/amd64 --network none --pull=false \
  --build-arg "CCP_SOURCE_REVISION=$revision" --build-arg "CCP_PREVIEW_ARCHIVE_SHA256=$digest" \
  --tag "$image" --file "$repo/Dockerfile.react-preview" "$payload"
image_id="$(docker image inspect --format '{{.Id}}' "$image")"
[[ "$image_id" =~ ^sha256:[0-9a-f]{64}$ ]]
docker image save "$image" | gzip -n > "$tmp/$name"
(cd "$tmp" && sha256sum "$name" > "$name.sha256")
ln "$tmp/$name" "$out/$name"
if ! ln "$tmp/$name.sha256" "$out/$name.sha256"; then
  rm -f -- "$out/$name"; exit 1
fi
printf 'react_container_package=PASS source_sha=%s preview_archive_sha256=%s image_id=%s archive_sha256=%s production=false\n' \
  "$revision" "$digest" "$image_id" "$(cut -d ' ' -f1 "$out/$name.sha256")"

#!/usr/bin/env bash
# Run only in disposable CI, after the exact packaged archive was tested.
set -euo pipefail
test "${CCP_DISPOSABLE_KIND_SMOKE:-}" = 1
test -n "${EXPECTED_SOURCE_SHA:-}" && test -n "${CCP_PD_CANDIDATE_OUTPUT:-}"
test "$(git rev-parse --verify HEAD)" = "$EXPECTED_SOURCE_SHA"
test "$(go env GOVERSION)" = go1.27.4
dir="$CCP_PD_CANDIDATE_OUTPUT"
manifest_digest="${EXPECTED_CANDIDATE_CHECKSUMS:-}"
[[ "$manifest_digest" =~ ^[0-9a-f]{64}$ ]]
test "$(sha256sum "$dir/SHA256SUMS" | cut -d ' ' -f1)" = "$manifest_digest"
python3 -B scripts/pd-cleanup-candidate.py verify --source "$EXPECTED_SOURCE_SHA" \
  --expect-checksums "$manifest_digest" "$dir"
tag="$(jq -er .image_tag "$dir/BUILD-INFO.json")"
image_id="$(jq -er .image_config_id "$dir/BUILD-INFO.json")"
work="$(mktemp -d)"
cid=""
loaded=false
cleanup() {
  rc=$?
  if [[ -n "$cid" ]]; then docker rm "$cid" >/dev/null || rc=1; fi
  if [[ "$loaded" == true ]]; then docker image rm "$tag" >/dev/null || rc=1; fi
  rm -rf "$work" || rc=1
  exit "$rc"
}
trap cleanup EXIT
# Don't replace an existing local tag. Reload the actual downloadable archive.
if docker image inspect "$tag" >/dev/null 2>&1; then
  echo 'refusing to overwrite existing cleanup image' >&2; exit 1
fi
docker load --input "$dir/cleanup-image.tar"
loaded=true
test "$(docker image inspect --format '{{.Id}}' "$tag")" = "$image_id"
test "$(docker run --rm --network none "$tag" --version)" = "ccp-pd-cleanup $EXPECTED_SOURCE_SHA (commit $EXPECTED_SOURCE_SHA, built 1970-01-01T00:00:00Z)"
cid="$(docker create "$tag")"
docker cp "$cid:/usr/local/bin/ccp-pd-cleanup" "$work/ccp-pd-cleanup"
python3 -B scripts/pd-cleanup-candidate.py verify --source "$EXPECTED_SOURCE_SHA" \
  --expect-checksums "$manifest_digest" --binary "$work/ccp-pd-cleanup" "$dir"
bash scripts/release-sbom-schema-ci.sh "$dir/SBOM.cdx.json"
# Same pinned scanner and fail-closed policy as the native bundle; check
# this extracted binary itself, not the otherwise separately scanned source.
GOBIN="$work" GOFLAGS='' go install golang.org/x/vuln/cmd/govulncheck@v1.10.0
go version -m "$work/govulncheck" | grep -E 'mod[[:space:]]+golang.org/x/vuln[[:space:]]+v1\.10\.0([[:space:]]|$)'
status=0
"$work/govulncheck" -db https://vuln.go.dev -show verbose -mode binary "$work/ccp-pd-cleanup" >"$work/scan.log" 2>&1 || status=$?
cat "$work/scan.log"
if [[ "$status" -ne 0 ]] || grep -Eq '^Vulnerability #[0-9]+:' "$work/scan.log"; then
  echo 'pd_cleanup_binary_vulnerability_gate=FAIL' >&2; exit 1
fi
printf 'pd_cleanup_candidate_delivery=PASS source_sha=%s checksums_sha256=%s image_config_id=%s image_reload=verified helm=installed_from_package sbom=linked_go_schema_verified vulnerability_records=0 production=false signed=false\n' \
  "$EXPECTED_SOURCE_SHA" "$manifest_digest" "$image_id"

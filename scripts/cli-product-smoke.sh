#!/usr/bin/env bash
# Run only in an isolated checkout. This creates repository-local bin/.
set -euo pipefail
cd "$(dirname "$0")/.."

if [[ -e bin || -L bin || -e dist || -L dist ]]; then
  echo 'CLI product smoke requires a clean checkout without bin/ or dist/' >&2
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
# Keep the zero-epoch parser regression separate from the deliverable.
test "$(SOURCE_DATE_EPOCH=0 sh scripts/build-date.sh)" = '1970-01-01T00:00:00Z'
test "$(SOURCE_DATE_EPOCH=00042 sh scripts/build-date.sh)" = '1970-01-01T00:00:42Z'
# Exercise the default packaging policy, even if CI inherited an override.
unset SOURCE_DATE_EPOCH
commit_epoch="$(git show -s --format=%ct "$revision")"
[[ "$commit_epoch" =~ ^[1-9][0-9]*$ ]]
expected_build_date="$(date -u -d "@$commit_epoch" '+%Y-%m-%dT%H:%M:%SZ')"
make package
# Packaging must not build the independently delivered PD cleanup worker.
test "$(find bin -mindepth 1 -maxdepth 1 | wc -l)" -eq 5
test ! -e bin/ccp-pd-cleanup && test ! -L bin/ccp-pd-cleanup
os="$(go env GOOS)"
arch="$(go env GOARCH)"
root="ccp-candidate-$revision-$os-$arch"
archive="$root.tar.gz"
(cd dist && sha256sum -c "$archive.sha256")
# Exercise the same pre-install verifier offered to consumers; it validates
# the downloaded archive before writing the new private directory and never
# executes the payload. The independent checksum and installed checks remain.
python3 -B scripts/test_verify_candidate.py
python3 -B scripts/verify-candidate.py --expect-source "$revision" --extract-to "$run_dir" "dist/$archive"
bundle="$run_dir/$root"
(cd "$bundle" && sha256sum -c SHA256SUMS)
test "$(find "$bundle/bin" -maxdepth 1 -type f | wc -l)" -eq 5
saver="$bundle/scripts/save-gpu-observation.sh"
cmp scripts/save-gpu-observation.sh "$saver"
test -x "$saver"
grep -F '  ./scripts/save-gpu-observation.sh' "$bundle/SHA256SUMS"
test "$(find "$bundle/scripts" -type f | wc -l)" -eq 1
test ! -e "$bundle/migrations/candidates"
test ! -e "$bundle/migrations/tests"
test ! -e "$bundle/.git"
# The installed README must not require a source checkout for the Live guide.
for guide in docs/product/LIVE-CONSOLE-LOCAL-QUICKSTART.md \
  docs/product/DEMO-CONSOLE-QUICKSTART.md docs/security/CONSOLE-SESSION-V0.md; do
  cmp "$guide" "$bundle/$guide"
  grep -F "  ./$guide" "$bundle/SHA256SUMS"
done
test "$(find "$bundle/docs" -type f | wc -l)" -eq 3
for file in charts/ccp-console-reader/Chart.yaml \
  charts/ccp-console-reader/values.yaml \
  charts/ccp-console-reader/README.md \
  charts/ccp-console-reader/templates/reader.yaml; do
  cmp "$file" "$bundle/$file"
  grep -F "  ./$file" "$bundle/SHA256SUMS"
done
test "$(find "$bundle/charts" -type f | wc -l)" -eq 4
for file in native/nvml_probe/main.c native/nvml_probe/README.md; do
  cmp "$file" "$bundle/$file"
  grep -F "  ./$file" "$bundle/SHA256SUMS"
done
test "$(find "$bundle/native" -type f | wc -l)" -eq 2
test ! -e "$bundle/native/nvml_probe/testdata"
test ! -e "$bundle/native/nvml_probe/test_fixture.sh"
grep -F 'docs/product/LIVE-CONSOLE-LOCAL-QUICKSTART.md' "$bundle/README.md"
grep -F 'For an extracted candidate bundle' "$bundle/docs/product/LIVE-CONSOLE-LOCAL-QUICKSTART.md"
for migration in migrations/[0-9][0-9][0-9][0-9]_*.sql; do
  cmp "$migration" "$bundle/migrations/${migration##*/}"
done
test "$(find "$bundle/migrations" -maxdepth 1 -type f | wc -l)" -eq "$(find migrations -maxdepth 1 -name '[0-9][0-9][0-9][0-9]_*.sql' -type f | wc -l)"
grep -Fx "source_sha=$revision" "$bundle/BUILD-INFO.txt"
grep -Fx "build_date=$expected_build_date" "$bundle/BUILD-INFO.txt"
grep -Fx 'production=false' "$bundle/BUILD-INFO.txt"
# Verify the manifest detects byte changes without corrupting the deliverable.
cp -a "$bundle" "$run_dir/tampered"
printf '\n-- modified fixture\n' >> "$run_dir/tampered/migrations/$(basename "$(find "$bundle/migrations" -maxdepth 1 -type f | sort | head -n 1)")"
if (cd "$run_dir/tampered" && sha256sum -c SHA256SUMS > /dev/null 2>&1); then
  echo 'bundle manifest did not detect changed migration' >&2; exit 1
fi
printf 'candidate_bundle_extracted=PASS source_sha=%s binaries=5 numbered_migrations=verified tamper=denied production=false\n' "$revision"

for binary in ccp-demo ccp-console compute-control-panel migrate kueue-observe; do
  expected="$binary candidate-$revision (commit $revision, built $expected_build_date)"
  for flag in -version --version; do
    actual="$(env DATABASE_URL=not-used LISTEN_ADDR=invalid MIGRATIONS_DIR=/nonexistent "$bundle/bin/$binary" "$flag")"
    if [[ "$actual" != "$expected" ]]; then
      printf 'unexpected %s version: %s\n' "$binary" "$actual" >&2
      exit 1
    fi
  done
  # A version query cannot hide a malformed invocation or start a service.
  for invalid in --version=true --version=false; do
    status=0
    timeout 10s env DATABASE_URL=not-used LISTEN_ADDR=invalid MIGRATIONS_DIR=/nonexistent \
      "$bundle/bin/$binary" "$invalid" > "$run_dir/invalid-version.stdout" 2> "$run_dir/invalid-version.stderr" || status=$?
    [[ "$status" == 1 || "$status" == 2 ]]
    test ! -s "$run_dir/invalid-version.stdout"
  done
  status=0
  timeout 10s env DATABASE_URL=not-used LISTEN_ADDR=invalid MIGRATIONS_DIR=/nonexistent \
    "$bundle/bin/$binary" --version --unexpected > "$run_dir/invalid-version.stdout" 2> "$run_dir/invalid-version.stderr" || status=$?
  [[ "$status" == 1 || "$status" == 2 ]]
  test ! -s "$run_dir/invalid-version.stdout"
done

printf '%s\n' 'candidate_version_contract=PASS binaries=5 standalone=verified malformed=denied'

printf 'candidate_build_date=PASS source_sha=%s source_commit_epoch=%s build_date=%s binaries=5 epoch_zero_fixture=verified\n' \
  "$revision" "$commit_epoch" "$expected_build_date"

# Compile the extracted native C source with the repository's CPU-only
# fixture and exercise the unpacked control-plane binary. Neither test
# helper nor fake driver/header is included in the archive.
cc -std=c11 -Wall -Wextra -Werror -I native/nvml_probe/testdata \
  "$bundle/native/nvml_probe/main.c" native/nvml_probe/testdata/fake_nvml.c -o "$run_dir/nvml-fixture"
printf '%s\n' 'candidate_native_probe_source=PASS source=archive compiled=cpu_fixture vendor_driver=false fixture_packaged=false'
cat > "$run_dir/smi-fixture" <<'EOF'
#!/bin/sh
set -eu
test "$#" -eq 2
test "$2" = '--format=csv,noheader,nounits'
if test "$1" = '--query-gpu=uuid,driver_version,mig.mode.current,mig.mode.pending'; then
  case "${CCP_HOST_FIXTURE_MODE:-normal}" in
    failure) echo 'private vendor diagnostic' >&2; exit 1 ;;
    mismatch) printf 'GPU-aaaaaaaa-0000-1111-2222-cccccccccccc, 570.42.01, Disabled, Disabled\n'; exit 0 ;;
    malformed) printf 'GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb, invalid, Disabled, Disabled\n'; exit 0 ;;
    duplicate) printf 'GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb, 570.42.01, Disabled, Disabled\n'
      printf 'GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb, 570.42.01, Disabled, Disabled\n'; exit 0 ;;
    oversized) exec head -c 4194305 /dev/zero ;;
    timeout) exec sleep 10 ;;
    enabled) printf 'GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb, 570.42.01, Enabled, Disabled\n'; exit 0 ;;
    mutate) printf '\n# changed after observation\n' >> "$0" ;;
  esac
  if test "${CCP_NVML_FIXTURE_MODE:-}" = mixed && test "${CCP_HOST_FIXTURE_MODE:-normal}" != incomplete; then
    printf 'GPU-aaaaaaaa-0000-1111-2222-cccccccccccc, 570.42.01, Disabled, Enabled\n'
  fi
  printf 'GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb, 570.42.01, [N/A], [N/A]\n'
  exit 0
fi
test "$1" = '--query-gpu=uuid,memory.total,memory.used'
if test "${CCP_NVML_FIXTURE_MODE:-}" = mixed; then
  printf 'GPU-aaaaaaaa-0000-1111-2222-cccccccccccc, %s, 2\n' "${CCP_SMI_FIXTURE_TOTAL:-8192}"
fi
printf 'GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb, %s, 17\n' "${CCP_SMI_FIXTURE_TOTAL:-8192}"
EOF
chmod 0700 "$run_dir/smi-fixture"
observe() {
  env LISTEN_ADDR=invalid DATABASE_URL=not-used \
    CCP_NVML_PROBE="$run_dir/nvml-fixture" CCP_NVIDIA_SMI="$run_dir/smi-fixture" \
    CCP_EXPECTED_GPU_UUIDS="$1" CCP_NVML_FIXTURE_MODE="$2" CCP_SMI_FIXTURE_TOTAL="$3" \
    "$bundle/bin/compute-control-panel" --observe-nvidia "${@:4}"
}
uuid=GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb
observe "$uuid" normal 8192 | jq -e --arg revision "$revision" --arg uuid "$uuid" '
  .schema == "ccp.nvidia-observation.v1" and
  (.build | contains($revision)) and .uuid_memory_matched == true and
  .signed == false and .capacity_authority == false and
  (.comparison.nvml.Devices | length) == 1 and
  .comparison.nvml.Devices[0] == {
    UUID: $uuid, TotalBytes: 8589934592, UsedBytes: 1048576,
    TemperatureC: 42, VolatileUncorrectedECC: 0, GPUUtilizationPercent: 67, MemoryActivityPercent: 23
  } and
  .comparison.nvidia_smi.Devices == [{UUID: $uuid, TotalMiB: 8192, UsedMiB: 17}]
' > /dev/null
observe "$uuid" unsupported 8192 | jq -e '
  .comparison.nvml.Devices[0].TemperatureC == null and
  .comparison.nvml.Devices[0].VolatileUncorrectedECC == null and
  .comparison.nvml.Devices[0].GPUUtilizationPercent == null and
  .comparison.nvml.Devices[0].MemoryActivityPercent == null
' > /dev/null
# An unsupported activity query must not suppress independent memory/temperature
# signals, and a measured 0% must not be replaced with null.
observe "$uuid" util-unsupported 8192 | jq -e '
  .comparison.nvml.Devices[0] |
  .TemperatureC == 42 and .VolatileUncorrectedECC == 0 and
  .GPUUtilizationPercent == null and .MemoryActivityPercent == null
' > /dev/null
observe "$uuid" util-idle 8192 | jq -e '
  .comparison.nvml.Devices[0] |
  .GPUUtilizationPercent == 0 and .MemoryActivityPercent == 0
' > /dev/null
observe "$uuid" util-boundary 8192 | jq -e '
  .comparison.nvml.Devices[0] |
  .GPUUtilizationPercent == 100 and .MemoryActivityPercent == 100
' > /dev/null
deny_observation() {
  local status=0 expected="$1"
  shift
  observe "$1" "$2" "$3" > "$run_dir/denied.json" 2> "$run_dir/denied.log" || status=$?
  test "$status" -eq 1
  test ! -s "$run_dir/denied.json"
  grep -F 'NVIDIA observation failed' "$run_dir/denied.log" >/dev/null
  grep -F "reason_code=$expected" "$run_dir/denied.log" >/dev/null
  grep -F 'hint=' "$run_dir/denied.log" >/dev/null
  for private in "$uuid" "$run_dir" 8589934592 8190; do
    if grep -F -- "$private" "$run_dir/denied.log"; then exit 1; fi
  done
  if grep -F 'control plane listening' "$run_dir/denied.log"; then exit 1; fi
}
deny_observation GPU_LOCAL_CONFIG "" normal 8192
deny_observation GPU_LOCAL_CONFIG "$uuid $uuid" normal 8192
deny_observation GPU_INVENTORY_MISMATCH GPU-aaaaaaaa-0000-1111-2222-cccccccccccc normal 8192
deny_observation GPU_NVML_FAILED "$uuid" late-fail 8192
for mode in util-fail util-gpu-invalid util-memory-invalid util-late-fail; do
  deny_observation GPU_NVML_FAILED "$uuid" "$mode" 8192
done
printf '%s\n' 'installed_nvidia_utilization=PASS measured=verified zero=verified boundary=verified unsupported=verified failure=denied invalid=denied late_failure=denied physical_gpu=false'
deny_observation GPU_INVENTORY_MISMATCH "$uuid" normal 8190
deny_observation GPU_SMI_FAILED "$uuid" normal malformed
printf '%s\n' 'installed_nvidia_diagnostics=PASS stages=4 redaction=verified no_partial_report=true'
printf '%s\n' 'installed_nvidia_observation=PASS cpu_fixture=true physical_gpu=false signed=false capacity_authority=false mismatch=denied listener=none'

observe "$uuid" normal 8192 --html > "$run_dir/nvidia-observation.html"
observe "$uuid" util-idle 8192 --html > "$run_dir/nvidia-idle.html"
observe "$uuid" util-unsupported 8192 --html > "$run_dir/nvidia-unsupported.html"
# Deliberately reverse the SMI row order; the second native device has zero
# memory/temp and unsupported activity, but a measured nonzero ECC count.
second_uuid=GPU-aaaaaaaa-0000-1111-2222-cccccccccccc
observe "$uuid $second_uuid" mixed 8192 --html > "$run_dir/nvidia-mixed.html"
test "$(grep -o 'class="index-row"' "$run_dir/nvidia-mixed.html" | wc -l)" -eq 2
grep -F "href=\"#device-$second_uuid\"" "$run_dir/nvidia-mixed.html" >/dev/null
grep -F '约 0 B / 8.00 GiB' "$run_dir/nvidia-mixed.html" >/dev/null
for expected in "$revision" "$uuid" '1048576 / 8589934592 bytes' '17 / 8192 MiB' \
  'value="67" aria-label="NVML GPU utilization percent"' \
  'value="23" aria-label="NVML memory access activity percent"' '未签名 · 非容量权威'; do
  grep -F -- "$expected" "$run_dir/nvidia-observation.html" >/dev/null
done
grep -F 'value="0" aria-label="NVML GPU utilization percent"' "$run_dir/nvidia-idle.html" >/dev/null
grep -F 'value="0" aria-label="NVML memory access activity percent"' "$run_dir/nvidia-idle.html" >/dev/null
test "$(grep -o '>未支持</div>' "$run_dir/nvidia-unsupported.html" | wc -l)" -eq 2
if grep -F 'aria-label="NVML GPU utilization percent"' "$run_dir/nvidia-unsupported.html"; then exit 1; fi
for report in "$run_dir/nvidia-observation.html" "$run_dir/nvidia-idle.html" "$run_dir/nvidia-unsupported.html" "$run_dir/nvidia-mixed.html"; do
  grep -F "default-src 'none'" "$report" >/dev/null
  if grep -E '<script|<iframe|<link|<form' "$report"; then exit 1; fi
  if grep -F -- "$run_dir" "$report"; then exit 1; fi
done
status=0
observe "$uuid" util-late-fail 8192 --html > "$run_dir/denied.html" 2> "$run_dir/denied.log" || status=$?
test "$status" -eq 1
test ! -s "$run_dir/denied.html"
grep -F 'reason_code=GPU_NVML_FAILED' "$run_dir/denied.log" >/dev/null
for private in "$uuid" "$run_dir"; do
  if grep -F -- "$private" "$run_dir/denied.log"; then exit 1; fi
done
printf '%s\n' 'installed_nvidia_html=PASS measured=verified zero=verified unsupported=verified late_failure=denied offline=true physical_gpu=false'

# Exercise safe publication using the archived helper and real installed CLI.
# Failure and a racing retry must not leave empty/partial public reports or
# change existing evidence. The path contains a space to test argument quoting.
private_reports="$run_dir/private reports"
mkdir -m 0700 "$private_reports"
save_observation() {
  env LISTEN_ADDR=invalid DATABASE_URL=not-used \
    CCP_NVML_PROBE="$run_dir/nvml-fixture" CCP_NVIDIA_SMI="$run_dir/smi-fixture" \
    CCP_EXPECTED_GPU_UUIDS="$uuid" CCP_NVML_FIXTURE_MODE="$1" CCP_SMI_FIXTURE_TOTAL=8192 \
    "$saver" "${@:2}"
}
saved="$private_reports/report.json"
save_observation normal --observe-nvidia "$saved"
test "$(stat -c %a "$saved")" = 600
jq -e --arg revision "$revision" --arg uuid "$uuid" \
  '(.build | contains($revision)) and .comparison.nvml.Devices[0].UUID == $uuid and
   .signed == false and .capacity_authority == false' "$saved" >/dev/null
cp "$saved" "$run_dir/saved-original.json"
save_observation normal --observe-nvidia --html "$private_reports/report.html"
test "$(stat -c %a "$private_reports/report.html")" = 600
grep -F "$revision" "$private_reports/report.html" >/dev/null
grep -F "default-src 'none'" "$private_reports/report.html" >/dev/null
deny_save() {
  local status=0
  save_observation "$@" > "$run_dir/save.stdout" 2> "$run_dir/save.stderr" || status=$?
  test "$status" -eq 1
  test ! -s "$run_dir/save.stdout"
}
deny_save util-late-fail --observe-nvidia "$saved"
grep -F 'output already exists' "$run_dir/save.stderr" >/dev/null
cmp "$saved" "$run_dir/saved-original.json"
for ext in json html; do
  flags=()
  if [[ "$ext" == html ]]; then flags=(--html); fi
  deny_save util-late-fail --observe-nvidia "${flags[@]}" "$private_reports/failed.$ext"
  test ! -e "$private_reports/failed.$ext"
  grep -F 'reason_code=GPU_NVML_FAILED' "$run_dir/save.stderr" >/dev/null
done
ln -s "$saved" "$private_reports/link.json"
mkdir "$private_reports/existing"
mkfifo "$private_reports/pipe"
for name in link.json existing pipe; do
  deny_save normal --observe-nvidia "$private_reports/$name"
  grep -F 'output already exists' "$run_dir/save.stderr" >/dev/null
done
cmp "$saved" "$run_dir/saved-original.json"

# The optional private receipt binds the installed comparison to its reviewed
# source and executable fingerprints, plus a separate read-only driver/MIG
# sample. CPU fixtures must retain explicit non-authoritative status.
host_receipt="$private_reports/host-evidence.json"
export CCP_EXPECTED_SOURCE_SHA="$revision"
save_observation normal --observe-nvidia --host-evidence "$host_receipt"
test "$(stat -c %a "$host_receipt")" = 600
jq -e --arg rev "$revision" --arg uuid "$uuid" \
  --arg binary "$(sha256sum "$bundle/bin/compute-control-panel" | cut -d' ' -f1)" \
  --arg manifest "$(sha256sum "$bundle/SHA256SUMS" | cut -d' ' -f1)" \
  --arg build_info "$(sha256sum "$bundle/BUILD-INFO.txt" | cut -d' ' -f1)" \
  --arg probe "$(sha256sum "$run_dir/nvml-fixture" | cut -d' ' -f1)" \
  --arg smi "$(sha256sum "$run_dir/smi-fixture" | cut -d' ' -f1)" \
  --arg native_source "$(sha256sum "$bundle/native/nvml_probe/main.c" | cut -d' ' -f1)" '
  .schema == "ccp.nvidia-host-evidence.v1" and .source_sha == $rev and
  .physical_gpu_verified == false and .local_host_attested == false and
  .signed == false and .capacity_authority == false and .operator_review_required == true and
  .sha256 == {ccp_binary:$binary, bundle_manifest:$manifest, native_probe:$probe,
              nvidia_smi:$smi, native_probe_source:$native_source, build_info:$build_info} and
  .observation.uuid_memory_matched == true and
  .observation.comparison.nvml.Devices[0].UUID == $uuid and
  .driver_metadata.devices == [{uuid:$uuid,driver_version:"570.42.01",mig_current:"[N/A]",mig_pending:"[N/A]"}]
' "$host_receipt" >/dev/null
cp "$host_receipt" "$run_dir/host-receipt-original.json"
deny_save normal --observe-nvidia --host-evidence "$host_receipt"
cmp "$host_receipt" "$run_dir/host-receipt-original.json"
CCP_HOST_FIXTURE_MODE=enabled save_observation normal --observe-nvidia --host-evidence "$private_reports/host-mig.json"
jq -e '.driver_metadata.devices[0].mig_current == "Enabled" and .physical_gpu_verified == false' "$private_reports/host-mig.json" >/dev/null

for fixture in failure mismatch malformed duplicate oversized timeout; do
  CCP_HOST_FIXTURE_MODE="$fixture" deny_save normal --observe-nvidia --host-evidence "$private_reports/host-denied.json"
  test ! -e "$private_reports/host-denied.json"
  grep -F 'HOST_EVIDENCE_DRIVER' "$run_dir/save.stderr" >/dev/null
  if grep -F -e "private vendor diagnostic" -e "$uuid" -e "$run_dir" "$run_dir/save.stderr"; then exit 1; fi
done
# Metadata may be returned in a different order, but cannot omit any device.
host_multi() {
  env LISTEN_ADDR=invalid DATABASE_URL=not-used CCP_NVML_PROBE="$run_dir/nvml-fixture" \
    CCP_NVIDIA_SMI="$run_dir/smi-fixture" CCP_EXPECTED_GPU_UUIDS="$uuid $second_uuid" \
    CCP_NVML_FIXTURE_MODE=mixed CCP_SMI_FIXTURE_TOTAL=8192 \
    "$saver" --observe-nvidia --host-evidence "$1"
}
host_multi "$private_reports/host-multi.json"
jq -e --arg a "$uuid" --arg b "$second_uuid" '
  [.driver_metadata.devices[].uuid] == [$a,$b] and
  .driver_metadata.devices[1].mig_current == "Disabled" and
  .driver_metadata.devices[1].mig_pending == "Enabled"
' "$private_reports/host-multi.json" >/dev/null
status=0
CCP_HOST_FIXTURE_MODE=incomplete host_multi "$private_reports/host-denied.json" > "$run_dir/save.stdout" 2> "$run_dir/save.stderr" || status=$?
test "$status" -eq 1
test ! -e "$private_reports/host-denied.json"
grep -F 'HOST_EVIDENCE_DRIVER' "$run_dir/save.stderr" >/dev/null
CCP_EXPECTED_SOURCE_SHA=wrong deny_save normal --observe-nvidia --host-evidence "$private_reports/host-denied.json"
grep -F 'HOST_EVIDENCE_CONFIG' "$run_dir/save.stderr" >/dev/null
CCP_EXPECTED_SOURCE_SHA=0000000000000000000000000000000000000000 deny_save normal --observe-nvidia --host-evidence "$private_reports/host-denied.json"
grep -F 'HOST_EVIDENCE_IDENTITY' "$run_dir/save.stderr" >/dev/null
deny_save util-late-fail --observe-nvidia --host-evidence "$private_reports/host-denied.json"
grep -F 'HOST_EVIDENCE_OBSERVATION' "$run_dir/save.stderr" >/dev/null
grep -F 'reason_code=GPU_NVML_FAILED' "$run_dir/save.stderr" >/dev/null
# A changed executable detected after the metadata query rejects the receipt.
cp "$run_dir/smi-fixture" "$run_dir/smi-original"
CCP_HOST_FIXTURE_MODE=mutate deny_save normal --observe-nvidia --host-evidence "$private_reports/host-denied.json"
grep -F 'HOST_EVIDENCE_INTEGRITY' "$run_dir/save.stderr" >/dev/null
cp "$run_dir/smi-original" "$run_dir/smi-fixture"
test ! -e "$private_reports/host-denied.json"
# A damaged extracted payload is rejected before the collector runs.
printf '\nmodified fixture\n' >> "$bundle/native/nvml_probe/README.md"
deny_save normal --observe-nvidia --host-evidence "$private_reports/host-denied.json"
grep -F 'HOST_EVIDENCE_INTEGRITY' "$run_dir/save.stderr" >/dev/null
cp native/nvml_probe/README.md "$bundle/native/nvml_probe/README.md"
test ! -e "$private_reports/host-denied.json"
(cd "$bundle" && sha256sum -c SHA256SUMS >/dev/null)
printf '%s\n' 'installed_nvidia_host_evidence=PASS source=verified fingerprints=verified driver_mig=verified failures=denied private=true physical_gpu=false signed=false capacity_authority=false'

mkdir -m 0755 "$run_dir/not-private"
deny_save normal --observe-nvidia "$run_dir/not-private/report.json"
test ! -e "$run_dir/not-private/report.json"
grep -F 'must not grant group or other access' "$run_dir/save.stderr" >/dev/null
for mode in --observe-node-nvidia --observe-node-gpu; do
  deny_save normal "$mode" --html "$private_reports/denied-node.html"
  test ! -e "$private_reports/denied-node.html"
done
# Deterministically create a competing target *during* collection, after
# the saver pre-check. A late collision must preserve the competing bytes.
cat > "$run_dir/collision-probe" <<'EOF'
#!/bin/sh
set -eu
printf 'competing evidence\n' > "$CCP_COLLISION_DEST"
exec "$CCP_COLLISION_NATIVE" "$@"
EOF
chmod 0700 "$run_dir/collision-probe"
collision="$private_reports/collision.json"
status=0
env LISTEN_ADDR=invalid DATABASE_URL=not-used \
  CCP_NVML_PROBE="$run_dir/collision-probe" CCP_NVIDIA_SMI="$run_dir/smi-fixture" \
  CCP_EXPECTED_GPU_UUIDS="$uuid" CCP_NVML_FIXTURE_MODE=normal CCP_SMI_FIXTURE_TOTAL=8192 \
  CCP_COLLISION_DEST="$collision" CCP_COLLISION_NATIVE="$run_dir/nvml-fixture" \
  "$saver" --observe-nvidia "$collision" > "$run_dir/collision.stdout" 2> "$run_dir/collision.stderr" || status=$?
test "$status" -eq 1
test ! -s "$run_dir/collision.stdout"
grep -Fx 'competing evidence' "$collision" >/dev/null
grep -F 'cannot publish report without overwriting' "$run_dir/collision.stderr" >/dev/null
# Two independently started saves may only publish one destination.
(save_observation normal --observe-nvidia "$private_reports/race.json") 2> "$run_dir/race-a.log" &
race_a=$!
(save_observation normal --observe-nvidia "$private_reports/race.json") 2> "$run_dir/race-b.log" &
race_b=$!
status_a=0 status_b=0
wait "$race_a" || status_a=$?
wait "$race_b" || status_b=$?
[[ "$status_a:$status_b" == 0:1 || "$status_a:$status_b" == 1:0 ]]
test "$(stat -c %a "$private_reports/race.json")" = 600
jq -e '.uuid_memory_matched and (.signed | not)' "$private_reports/race.json" >/dev/null
test -z "$(find "$private_reports" -maxdepth 1 -name '.ccp-observation.*' -print -quit)"
printf '%s\n' 'installed_gpu_report_save=PASS json=verified html=verified mode=0600 failure=clean existing=preserved symlink=denied directory=denied fifo=denied shared_directory=denied late_collision=preserved race=one_winner physical_gpu=false'


# Test the installed Node-bound mode with the same CPU fixtures and a
# pinned, disposable TLS Node API; source unit tests alone do not exercise
# the downloaded binary or its build identity.
python3 -I scripts/installed-node-nvidia-smoke.py "$bundle/bin/compute-control-panel" \
  "$run_dir/nvml-fixture" "$run_dir/smi-fixture" "$revision"

# The installed scoped observation CLI must fail before reading credentials
# or opening a listener if the operator's identity/socket inputs are invalid.
scoped_binary="$bundle/bin/compute-control-panel"
scoped_env=(env -i PATH="$PATH" LISTEN_ADDR=invalid DATABASE_URL=not-used)
scoped_identity=(CCP_GPU_NODE_NAME=node CCP_GPU_NODE_UID=node-uid CCP_GPU_NAMESPACE=ns)
deny_scoped() {
  local status=0 expected="$1" code="$2"
  shift 2
  "$@" > "$run_dir/scoped-denied.json" 2> "$run_dir/scoped-denied.log" || status=$?
  test "$status" -eq 1
  test ! -s "$run_dir/scoped-denied.json"
  grep -F 'Scoped Node GPU observation failed' "$run_dir/scoped-denied.log" >/dev/null
  grep -F "$expected" "$run_dir/scoped-denied.log" >/dev/null
  grep -F "reason_code=$code" "$run_dir/scoped-denied.log" >/dev/null
  if grep -F -- "$run_dir" "$run_dir/scoped-denied.log"; then exit 1; fi
  if grep -F 'control plane listening' "$run_dir/scoped-denied.log"; then exit 1; fi
}
"$scoped_binary" --help | grep -F -- '--observe-node-gpu'
deny_scoped 'requires fixed identity and clean absolute socket path' GPU_SCOPE_CONFIG \
  "${scoped_env[@]}" "$scoped_binary" --observe-node-gpu
deny_scoped 'requires fixed identity and clean absolute socket path' GPU_SCOPE_CONFIG \
  "${scoped_env[@]}" "${scoped_identity[@]}" CCP_GPU_PODRESOURCES_SOCKET=relative.sock "$scoped_binary" --observe-node-gpu
deny_scoped 'PodResources endpoint is not a filesystem socket' GPU_SOCKET_CONFIG \
  "${scoped_env[@]}" "${scoped_identity[@]}" CCP_GPU_PODRESOURCES_SOCKET="$run_dir/missing.sock" "$scoped_binary" --observe-node-gpu
touch "$run_dir/regular.sock"
deny_scoped 'PodResources endpoint is not a filesystem socket' GPU_SOCKET_CONFIG \
  "${scoped_env[@]}" "${scoped_identity[@]}" CCP_GPU_PODRESOURCES_SOCKET="$run_dir/regular.sock" "$scoped_binary" --observe-node-gpu
# Bind a real Unix socket inode and close the descriptor before invocation.
# A symlink to a regular file would also fail with stat(), masking a
# regression from Lstat() to Stat(). No server is started by this fixture.
python3 - "$run_dir/real.sock" <<'PY'
import socket
import sys

with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as sock:
    sock.bind(sys.argv[1])
PY
ln -s "$run_dir/real.sock" "$run_dir/link.sock"
test -S "$run_dir/real.sock"
test -L "$run_dir/link.sock"
test -S "$run_dir/link.sock"
deny_scoped 'PodResources endpoint is not a filesystem socket' GPU_SOCKET_CONFIG \
  "${scoped_env[@]}" "${scoped_identity[@]}" CCP_GPU_PODRESOURCES_SOCKET="$run_dir/link.sock" "$scoped_binary" --observe-node-gpu
status=0
"${scoped_env[@]}" "$scoped_binary" --observe-node-gpu --observe-nvidia > "$run_dir/scoped-denied.json" 2> "$run_dir/scoped-denied.log" || status=$?
test "$status" -eq 2
test ! -s "$run_dir/scoped-denied.json"
grep -F 'unsupported arguments' "$run_dir/scoped-denied.log" >/dev/null
if grep -F 'control plane listening' "$run_dir/scoped-denied.log"; then exit 1; fi
printf '%s\n' 'installed_scoped_gpu_denial=PASS missing=denied relative=denied absent_socket=denied regular_file=denied symlink_to_socket=denied mixed_flags=denied stdout=empty listener=none'
deny_scoped 'requires fixed identity and clean absolute socket path' GPU_SCOPE_CONFIG \
  "${scoped_env[@]}" "$scoped_binary" --observe-node-gpu --html
deny_scoped 'PodResources endpoint is not a filesystem socket' GPU_SOCKET_CONFIG \
  "${scoped_env[@]}" "${scoped_identity[@]}" CCP_GPU_PODRESOURCES_SOCKET="$run_dir/link.sock" "$scoped_binary" --observe-node-gpu --html
printf '%s\n' 'installed_scoped_gpu_html_denial=PASS invalid_scope=denied symlink_to_socket=denied stdout=empty listener=none'

# Exercise the installed database preflight before any deployment writes.
# A local TCP fixture only records connection attempts; it is not PostgreSQL.
python3 - "$bundle/bin/compute-control-panel" <<'PY'
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import threading

with tempfile.TemporaryDirectory() as directory, socket.socket() as server:
    identity = Path(directory) / "identity.dsn"
    reader = Path(directory) / "reader.dsn"
    secret = "synthetic-test-secret-only"
    server.bind(("127.0.0.1", 0))
    server.listen()
    server.settimeout(0.1)
    port = server.getsockname()[1]
    attempted = threading.Event()
    stop = threading.Event()

    def accept():
        while not stop.is_set():
            try:
                conn, _ = server.accept()
                attempted.set()
                conn.close()
            except TimeoutError:
                pass

    worker = threading.Thread(target=accept, daemon=True)
    worker.start()

    def dsn(user, endpoint=port, options="sslmode=disable", host="127.0.0.1"):
        return f"postgres://{user}:{secret}@{host}:{endpoint}/pooldb?{options}"

    def write(path, value):
        path.write_text(value + "\n")
        path.chmod(0o600)

    env = dict(PATH=os.environ["PATH"], LISTEN_ADDR="invalid", DATABASE_URL="not-used",
               CCP_POOL_IDENTITY_DSN_FILE=str(identity), CCP_POOL_READER_DSN_FILE=str(reader),
               CCP_POOL_IDENTITY_LOGIN="identity", CCP_POOL_READER_LOGIN="reader",
               CCP_POOL_DATABASE="pooldb", CCP_POOL_HOST_ROUTES="required")
    cases = [
        ("missing_credentials", dsn("reader"), {"CCP_POOL_IDENTITY_DSN_FILE": ""}),
        ("same_login", dsn("reader"), {"CCP_POOL_READER_LOGIN": "identity"}),
        ("relative_path", dsn("reader"), {"CCP_POOL_READER_DSN_FILE": "reader.dsn"}),
        ("wrong_login", dsn("wrong"), {}),
        ("endpoint_drift", dsn("reader", endpoint=port + 1 if port < 65535 else port - 1), {}),
        ("duplicate_tls", dsn("reader", options="sslmode=disable&sslmode=verify-full"), {}),
        ("host_override", dsn("reader", options="sslmode=disable&host=example.invalid"), {}),
        ("remote_plaintext", dsn("reader", host="192.0.2.1"), {}),
        ("oversized", "x" * 8193, {}),
        ("bad_host_route_mode", dsn("reader"), {"CCP_POOL_HOST_ROUTES": "maybe"}),
    ]

    def check(extra, expected):
        result = subprocess.run([sys.argv[1], "--check-pool-database"],
                                env=env | extra, capture_output=True, text=True, timeout=15)
        assert result.returncode == 1 and not result.stdout
        assert expected in result.stderr
        assert secret not in result.stderr and "control plane listening" not in result.stderr

    try:
        write(identity, dsn("identity"))
        for name, value, extra in cases:
            write(reader, value)
            check(extra, "invalid configuration or credential file")
            assert not attempted.is_set(), name
        write(reader, dsn("reader"))
        check({}, "database connection or authority denied")
        assert attempted.wait(1), "valid config never reached the local TCP fixture"
        print("installed_pool_preflight_negative=PASS cases=11 invalid_connection=none "
              "valid_connection=attempted secret=redacted stdout=empty listener=none postgres=not_real")
    finally:
        stop.set()
        worker.join(timeout=1)
PY

# Live Console is now part of the local install, but requires credentials.
"$bundle/bin/ccp-console" --help 2>&1 | grep -F 'validate local configuration without listening or contacting Kubernetes'
"$bundle/bin/ccp-console" --help 2>&1 | grep -F 'verify configured Kubernetes Node inventory read without listening'
status=0
output="$("$bundle/bin/ccp-console" -check-config -admin-bcrypt-file "$run_dir/missing-verifier" 2>&1)" || status=$?
test "$status" -eq 1
grep -F 'console bcrypt verifier unavailable' <<<"$output"
if grep -F 'console HTTPS listener bound' <<<"$output"; then exit 1; fi
printf '%s\n' 'installed_live_console_cli=PASS metadata=verified missing_config=denied listener=none'

# Exercise recovery and session boundaries from the actual extracted binary.
# This uses only a disposable HTTPS Node-list fixture, not a Kind cluster.
python3 -I scripts/installed-console-smoke.py "$bundle/bin/ccp-console"

env DATABASE_URL=not-used MIGRATIONS_DIR=/nonexistent "$bundle/bin/migrate" --help | grep -F 'Usage: migrate'
status=0
output="$(env DATABASE_URL=not-used MIGRATIONS_DIR=/nonexistent "$bundle/bin/migrate" --dry-run 2>&1)" || status=$?
test "$status" -eq 2
grep -F 'does not accept arguments' <<<"$output"
if grep -E 'load migrations|open database|apply migrations' <<<"$output"; then
  echo 'unsupported CLI arguments reached migration processing' >&2
  exit 1
fi
# Exercise the same binary and free-port invocation documented for users.
# Run outside the source checkout with no usable database configured.
binary="$bundle/bin/compute-control-panel"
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

# Exercise the first user-facing Demo command from the extracted archive.
(
  cd "$run_dir"
  exec "$bundle/bin/ccp-demo" -addr 127.0.0.1:0
) >"$run_dir/demo.log" 2>&1 &
service_pid=$!
addr=
for ((attempt=0; attempt<50; attempt++)); do
  addr="$(sed -nE 's/.*synthetic observations only: http:\/\/(127\.0\.0\.1:[1-9][0-9]*).*/\1/p' "$run_dir/demo.log")"
  [[ -z "$addr" ]] || break
  kill -0 "$service_pid" 2>/dev/null || { cat "$run_dir/demo.log" >&2; exit 1; }
  sleep 0.1
done
[[ "$addr" =~ ^127\.0\.0\.1:[1-9][0-9]*$ ]] || { cat "$run_dir/demo.log" >&2; exit 1; }
base="http://$addr"
"${http[@]}" --fail "$base/" > "$run_dir/demo.html"
grep -F 'CCP Demo' "$run_dir/demo.html"
"${http[@]}" --fail "$base/assets/app.js" > "$run_dir/demo.js"
test -s "$run_dir/demo.js"
"${http[@]}" --fail "$base/api/v1/observations" |
  jq -e '.data_mode == "demo" and (.items | length > 0) and
    all(.items[]; .source == "synthetic/demo" and (.evidence_ref // "") == "") and
    any(.items[]; .resource.kind == "NodeGPUResource" and .status == "UNKNOWN")' >/dev/null
[[ "$("${http[@]}" -o /dev/null -w '%{http_code}' "$base/api/v1/compute-pool")" == 404 ]]
[[ "$("${http[@]}" -o /dev/null -w '%{http_code}' -X POST "$base/api/v1/observations")" == 405 ]]
# Hosted CLI acceptance supplies the real browser; local packaging can still
# be rehearsed explicitly without it, but cannot claim this browser result.
if [[ -n "${CCP_TEST_CHROME:-}" ]]; then
  report_browser_log="$(timeout 75s node cmd/ccp-console/browser_smoke.cjs "$CCP_TEST_CHROME" "$run_dir/nvidia-mixed.html" --nvidia-report)"
  printf '%s\n' "$report_browser_log"
  grep -Fx 'installed_nvidia_html_browser=PASS offline=verified responsive=320,390,768,1440 physical_gpu=false' <<<"$report_browser_log"
  grep -Fx 'installed_nvidia_html_index=PASS mixed_devices=verified uuid_join=verified keyboard=verified first_screen=320x667 fragments=local_only zero_vs_unsupported=verified physical_gpu=false' <<<"$report_browser_log"
  # Exercise the same production renderer with explicit synthetic Pod and
  # reference records, without needing the live kubelet socket on this runner.
  scoped_report_log="$(go test -count=1 -v ./cmd/compute-control-panel -run '^TestScopedNVIDIAHTMLReport$')"
  printf '%s\n' "$scoped_report_log"
  grep -F 'scoped_nvidia_html_browser=PASS fixture=synthetic references=separate offline=verified responsive=320,390,768,1440 physical_gpu=false' <<<"$scoped_report_log"
  grep -F 'scoped_nvidia_html_pod_index=PASS grouping=verified mixed_owners=verified opaque_ids=preserved first_screen=320x667 return_visible=verified keyboard=verified zero_refs=not_free physical_gpu=false' <<<"$scoped_report_log"
  browser_log="$(timeout 75s node cmd/ccp-console/browser_smoke.cjs "$CCP_TEST_CHROME" "$base" --demo)"
  printf '%s\n' "$browser_log"
  grep -Fx 'installed_demo_chromium=PASS data_mode=demo diagnostic_journey=verified mobile=verified physical_gpu=false' <<<"$browser_log"
  grep -Fx 'installed_demo_gpu_comparison=PASS counts=verified drilldown=verified keyboard=verified mobile=320 physical_gpu=false' <<<"$browser_log"
  grep -Fx 'installed_demo_gpu_freshness=PASS current_filter=verified unknown_expired_filter=verified physical_status=unverified' <<<"$browser_log"
  grep -Fx 'installed_demo_dashboard_tasks=PASS attention=verified gpu_entry=verified focus=verified responsive=320,390,768,1024,1440 physical_gpu=false' <<<"$browser_log"
  grep -Fx 'installed_demo_gpu_node_task=PASS unique_owners=2 attention=verified node_gpu_return=verified keyboard=verified first_screen=320x667 physical_gpu=false' <<<"$browser_log"
  grep -Fx 'installed_demo_attention_breakdown=PASS status_filter=verified focus=verified responsive=320,390,768,1024,1440 zero_disabled=verified' <<<"$browser_log"
else
  printf '%s\n' 'installed_demo_chromium=SKIP reason=CCP_TEST_CHROME_unset'
fi
kill -TERM "$service_pid"
for ((attempt=0; attempt<100; attempt++)); do
  kill -0 "$service_pid" 2>/dev/null || break
  sleep 0.1
done
if kill -0 "$service_pid" 2>/dev/null; then
  echo "installed Demo did not stop after SIGTERM" >&2
  cat "$run_dir/demo.log" >&2
  exit 1
fi
wait "$service_pid"
service_pid=
printf '%s\n' 'installed_demo_smoke=PASS data_mode=demo physical_capacity=false'

printf 'verified_cli_product_source_sha=%s\n' "$revision"

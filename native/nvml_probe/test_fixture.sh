#!/usr/bin/env bash
# CPU fixture only: never links the actual driver.
set -euo pipefail
root="$(cd -- "$(dirname -- "$0")/../.." && pwd)"
dir="$(mktemp -d)"
trap 'rm -rf "$dir"' EXIT
cc -std=c11 -Wall -Wextra -Werror -I "$root/native/nvml_probe/testdata" \
  "$root/native/nvml_probe/main.c" "$root/native/nvml_probe/testdata/fake_nvml.c" -o "$dir/probe"
cd "$root/internal/gpuobservation"
CCP_NVML_FIXTURE_PROBE="$dir/probe" go test -race -count=1 -v -run '^TestNVMLNativeFixture$' .

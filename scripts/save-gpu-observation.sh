#!/usr/bin/env bash
# Save one verified-bundle observation without overwriting prior private reports.
set -euo pipefail
umask 077
unset CDPATH

usage() {
  printf '%s\n' 'Usage: save-gpu-observation.sh {--observe-nvidia|--observe-node-nvidia|--observe-node-gpu} [--html] OUTPUT' >&2
  exit 2
}
fail() {
  printf 'GPU report save failed: %s\n' "$1" >&2
  exit 1
}
if [[ $# -lt 2 || $# -gt 3 ]]; then usage; fi
case "$1" in
  --observe-nvidia|--observe-node-nvidia|--observe-node-gpu) mode="$1"; shift ;;
  *) usage ;;
esac
args=("$mode")
if [[ $# -eq 2 ]]; then
  [[ "$1" == --html ]] || usage
  args+=(--html)
  shift
fi
output="$1"
name="${output##*/}"
[[ -n "$name" && "$name" != . && "$name" != .. ]] || usage

# The directory must already be private and controlled by this operator.
# Resolve it once; the operator must also protect its ancestors.
parent="$(cd -P -- "$(dirname -- "$output")" 2>/dev/null && pwd -P)" || fail 'output directory unavailable'
[[ -O "$parent" ]] || fail 'output directory must be owned by the caller'
permissions="$(stat -c '%a' -- "$parent" 2>/dev/null)" || fail 'output directory unavailable'
[[ "$permissions" =~ ^[0-7]{3,4}$ ]] && (( (8#$permissions & 077) == 0 )) ||
  fail 'output directory must not grant group or other access'
destination="$parent/$name"
[[ ! -e "$destination" && ! -L "$destination" ]] || fail 'output already exists; use a new filename'
bundle="$(cd -P -- "$(dirname -- "${BASH_SOURCE[0]}")/.." 2>/dev/null && pwd -P)" ||
  fail 'bundle directory unavailable'
binary="$bundle/bin/compute-control-panel"
[[ -f "$binary" && -x "$binary" ]] || fail 'verified bundle binary unavailable'

# GNU mktemp and ln are available on the supported native Linux platform.
# Keep the temporary report on the destination filesystem; ln -T creates
# a single new name atomically or fails, including directory/symlink races.
temporary="$(mktemp -- "$parent/.ccp-observation.XXXXXXXX" 2>/dev/null)" ||
  fail 'cannot create private temporary report'
trap 'rm -f -- "$temporary"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
"$binary" "${args[@]}" > "$temporary" || exit $?
[[ -s "$temporary" ]] || fail 'collector returned an empty report'
ln -T -- "$temporary" "$destination" 2>/dev/null ||
  fail 'cannot publish report without overwriting an existing path'

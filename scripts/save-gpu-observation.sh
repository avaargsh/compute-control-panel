#!/usr/bin/env bash
# Save verified-bundle observations without overwriting prior private reports.
set -euo pipefail
umask 077
unset CDPATH

usage() {
  printf '%s\n' \
    'Usage: save-gpu-observation.sh {--observe-nvidia|--observe-node-nvidia|--observe-node-gpu} [--html|--host-evidence] OUTPUT' \
    '       save-gpu-observation.sh MODE --series COUNT DELAY_SECONDS PRIVATE_REPORT_ROOT' >&2
  exit 2
}
fail() {
  printf 'GPU report save failed: %s\n' "$1" >&2
  exit 1
}
# Resolve once below an independently protected ancestor. Both single and
# series publication require the same private caller-owned directory boundary.
private_directory() {
  local directory permissions
  directory="$(cd -P -- "$1" 2>/dev/null && pwd -P)" || fail 'output directory unavailable'
  [[ -O "$directory" ]] || fail 'output directory must be owned by the caller'
  permissions="$(stat -c '%a' -- "$directory" 2>/dev/null)" || fail 'output directory unavailable'
  [[ "$permissions" =~ ^[0-7]{3,4}$ ]] && (( (8#$permissions & 077) == 0 )) ||
    fail 'output directory must not grant group or other access'
  printf '%s\n' "$directory"
}

if [[ $# -lt 2 || $# -gt 5 ]]; then usage; fi
case "$1" in
  --observe-nvidia|--observe-node-nvidia|--observe-node-gpu) mode="$1"; shift ;;
  *) usage ;;
esac
# A finite series reuses the installed one-shot saver and its identity
# bracket, redaction and atomic no-overwrite publication for every sample.
if [[ "$1" == --series ]]; then
  [[ $# -eq 4 ]] || usage
  count="$2"
  delay="$3"
  [[ "$count" =~ ^[1-9][0-9]{0,2}$ && "$delay" =~ ^[1-9][0-9]{0,3}$ ]] || usage
  (( count <= 120 && delay <= 3600 )) || usage
  root="$(private_directory "$4")" || exit $?
  bundle="$(cd -P -- "$(dirname -- "${BASH_SOURCE[0]}")/.." 2>/dev/null && pwd -P)" ||
    fail 'bundle directory unavailable'
  self="$bundle/scripts/save-gpu-observation.sh"
  [[ -f "$self" && -x "$self" && -f "$bundle/bin/compute-control-panel" && -x "$bundle/bin/compute-control-panel" ]] ||
    fail 'verified bundle binary or saver unavailable'
  run="$(mktemp -d -- "$root/series.XXXXXXXX" 2>/dev/null)" || fail 'cannot create private series directory'
  run_name="${run##*/}"
  # The plan is not an observation or a verdict. A new completion name is
  # linked atomically only after all sample publications succeed.
  (set -C; printf 'schema=ccp.gpu-observation-series.v1\nmode=%s\ncount=%s\ndelay_seconds=%s\n' \
    "$mode" "$count" "$delay" > "$run/plan.txt") 2>/dev/null || fail 'cannot record series plan'
  printf 'gpu_observation_series_start run=%s requested=%s delay_seconds=%s\n' "$run_name" "$count" "$delay"
  saved=0
  sleep_pid=
  interrupted() {
    # A signal sent only to the series shell must not wait an entire delay.
    # The current foreground collection, if any, is independently bounded.
    if [[ -n "$sleep_pid" ]]; then
      kill "$sleep_pid" 2>/dev/null || true
      wait "$sleep_pid" 2>/dev/null || true
    fi
    printf 'gpu_observation_series=INTERRUPTED run=%s saved=%s requested=%s\n' "$run_name" "$saved" "$count" >&2
    exit "$1"
  }
  trap 'interrupted 130' INT
  trap 'interrupted 143' TERM
  for ((sample=1; sample<=count; sample++)); do
    printf -v filename '%04d.json' "$sample"
    if "$self" "$mode" "$run/$filename"; then
      saved="$sample"
      printf 'gpu_observation_series_sample run=%s sample=%04d status=saved\n' "$run_name" "$sample"
    else
      status=$?
      printf 'gpu_observation_series=FAIL run=%s saved=%s requested=%s failed_sample=%04d\n' \
        "$run_name" "$saved" "$count" "$sample" >&2
      exit "$status"
    fi
    if (( sample < count )); then
      sleep "$delay" &
      sleep_pid=$!
      wait "$sleep_pid"
      sleep_pid=
    fi
  done
  ln -T -- "$run/plan.txt" "$run/complete.txt" 2>/dev/null || fail 'cannot mark completed series'
  printf 'gpu_observation_series=PASS run=%s saved=%s requested=%s physical_gpu=false signed=false capacity_authority=false\n' \
    "$run_name" "$count" "$count"
  exit 0
fi
[[ $# -le 2 ]] || usage
args=("$mode")
host_evidence=false
if [[ $# -eq 2 ]]; then
  case "$1" in
    --html) args+=(--html) ;;
    --host-evidence)
      [[ "$mode" == --observe-nvidia ]] || usage
      host_evidence=true ;;
    *) usage ;;
  esac
  shift
fi
# --html and --host-evidence are format flags, not output names.
# A missing OUTPUT, or any other flag-shaped residual, stops before the binary.
if [[ $# -ne 1 || "$1" == -* ]]; then usage; fi
output="$1"
name="${output##*/}"
[[ -n "$name" && "$name" != . && "$name" != .. ]] || usage

# The directory must already be private and controlled by this operator.
# Resolve it once; the operator must also protect its ancestors.
parent="$(private_directory "$(dirname -- "$output")")" || exit $?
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
if [[ "$host_evidence" == true ]]; then
  # This optional receipt is operator-side evidence, not an inventory publisher.
  # It is only supported in a previously independently verified bundle.
  command -v python3 >/dev/null || fail 'host evidence requires Python 3'
  python3 -B - "$bundle" > "$temporary" <<'PYTHON' || exit $?
import csv
import datetime
import hashlib
import json
import os
from pathlib import Path
import re
import resource
import stat
import subprocess
import sys
import tempfile

bundle = Path(sys.argv[1])
binary = bundle / "bin/compute-control-panel"
limit = 4 * 1024 * 1024


def reject(reason):
    # Never echo private inventory, paths or raw vendor errors.
    sys.exit("GPU host evidence failed: " + reason)


def digest(path):
    with path.open("rb") as stream:
        content = hashlib.sha256()
        for block in iter(lambda: stream.read(1024 * 1024), b""):
            content.update(block)
    return content.hexdigest()


def executable(value):
    path = Path(value)
    if (not path.is_absolute() or os.path.normpath(value) != value or
            not stat.S_ISREG(path.stat().st_mode) or not path.stat().st_mode & 0o111):
        reject("HOST_EVIDENCE_CONFIG")
    return path


def limit_output():
    resource.setrlimit(resource.RLIMIT_FSIZE, (limit, limit))


def run(args, seconds, diagnostic, safe_stderr=False):
    # Bound capture, including a faulty vendor executable; keep stderr private.
    with tempfile.TemporaryFile() as output:
        try:
            result = subprocess.run(args, stdin=subprocess.DEVNULL, stdout=output,
                                    stderr=None if safe_stderr else subprocess.DEVNULL, timeout=seconds,
                                    preexec_fn=limit_output)
        except (OSError, subprocess.SubprocessError):
            reject(diagnostic)
        if result.returncode != 0 or not 0 < output.tell() < limit:
            reject(diagnostic)
        output.seek(0)
        return output.read().decode("utf-8")


def now():
    return datetime.datetime.now(datetime.timezone.utc).isoformat()


def collect():
    revision = os.environ.get("CCP_EXPECTED_SOURCE_SHA", "")
    if not re.fullmatch(r"[0-9a-f]{40}", revision):
        reject("HOST_EVIDENCE_CONFIG")
    # Require an independently verified extraction; this checksum recheck
    # detects local damage, not a substituted manifest or signature forgery.
    if subprocess.run(["sha256sum", "--strict", "-c", "SHA256SUMS"], cwd=bundle,
                      stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=30).returncode:
        reject("HOST_EVIDENCE_INTEGRITY")
    info = dict(line.split("=", 1) for line in
                (bundle / "BUILD-INFO.txt").read_text().splitlines())
    if info.get("source_sha") != revision or info.get("production") != "false":
        reject("HOST_EVIDENCE_IDENTITY")
    build = f"compute-control-panel {info['version']} (commit {revision}, built {info['build_date']})"
    probe = executable(os.environ.get("CCP_NVML_PROBE", ""))
    smi = executable(os.environ.get("CCP_NVIDIA_SMI", ""))
    if probe.samefile(smi):
        reject("HOST_EVIDENCE_CONFIG")
    files = {
        "bundle_manifest": bundle / "SHA256SUMS",
        "build_info": bundle / "BUILD-INFO.txt",
        "ccp_binary": binary,
        "native_probe_source": bundle / "native/nvml_probe/main.c",
        "native_probe": probe,
        "nvidia_smi": smi,
    }
    before = {name: digest(path) for name, path in files.items()}
    # Reuse the existing validated UUID/total-memory comparison; no new
    # interpretation of activity, health, availability, or assignment.
    report = json.loads(run([binary, "--observe-nvidia"], 20, "HOST_EVIDENCE_OBSERVATION", safe_stderr=True))
    if (report.get("schema") != "ccp.nvidia-observation.v1" or report.get("build") != build or
            report.get("uuid_memory_matched") is not True or report.get("signed") is not False or
            report.get("capacity_authority") is not False):
        reject("HOST_EVIDENCE_IDENTITY")
    expected = {d["UUID"] for d in report["comparison"]["nvml"]["Devices"]}

    started = now()
    raw = run([smi, "--query-gpu=uuid,driver_version,mig.mode.current,mig.mode.pending",
               "--format=csv,noheader,nounits"], 5, "HOST_EVIDENCE_DRIVER")
    finished = now()
    devices = {}
    for row in csv.reader(raw.splitlines(), strict=True):
        if len(row) != 4:
            reject("HOST_EVIDENCE_DRIVER")
        uuid, driver, current, pending = (field.strip() for field in row)
        uuid = uuid[:4] + uuid[4:].lower()
        if (uuid not in expected or uuid in devices or
                not re.fullmatch(r"[0-9]+(?:\.[0-9]+)+", driver) or
                current not in ("Enabled", "Disabled", "[N/A]", "N/A", "NA", "[Not Supported]", "Not Supported") or
                pending not in ("Enabled", "Disabled", "[N/A]", "N/A", "NA", "[Not Supported]", "Not Supported")):
            reject("HOST_EVIDENCE_DRIVER")
        devices[uuid] = {"uuid": uuid, "driver_version": driver,
                         "mig_current": current, "mig_pending": pending}
    if not expected or set(devices) != expected or finished < started:
        reject("HOST_EVIDENCE_DRIVER")
    if before != {name: digest(path) for name, path in files.items()}:
        reject("HOST_EVIDENCE_INTEGRITY")
    return {
        "schema": "ccp.nvidia-host-evidence.v1",
        "source_sha": revision,
        "sha256": before,
        "observation": report,
        "driver_metadata": {"started_at": started, "finished_at": finished,
                            "devices": [devices[uuid] for uuid in sorted(devices)]},
        "physical_gpu_verified": False,
        "local_host_attested": False,
        "signed": False,
        "capacity_authority": False,
        "operator_review_required": True,
    }


try:
    receipt = collect()
except (OSError, ValueError, KeyError, TypeError, AttributeError, csv.Error, subprocess.SubprocessError):
    reject("HOST_EVIDENCE_INVALID")
json.dump(receipt, sys.stdout, indent=2)
print()
PYTHON
else
  "$binary" "${args[@]}" > "$temporary" || exit $?
fi
[[ -s "$temporary" ]] || fail 'collector returned an empty report'
ln -T -- "$temporary" "$destination" 2>/dev/null ||
  fail 'cannot publish report without overwriting an existing path'

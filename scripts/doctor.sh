#!/usr/bin/env bash
# Read-only report of local tools for the documented paths in this checkout.
# It does not install software, start containers, pull images, create clusters,
# write files, or contact the network. The only socket it may open is a
# loopback probe of the make demo address (127.0.0.1:8081).
set -euo pipefail

# Match the Makefile: use the Go SDK already on PATH. Do not let `go version`
# download a toolchain.
export GOTOOLCHAIN=local

failures=0
json_mode=false
json_port_state=unknown
json_checks=()
color_pass=''
color_warn=''
color_fail=''
color_reset=''

usage() {
  cat <<'EOF'
Usage: make doctor
       scripts/doctor.sh [--help | --json]

Report whether this machine has the tools each documented local path needs.
The check is read-only: it does not install software, start containers, pull
images, create clusters, write files, or use the network. It may open one
loopback socket to see whether 127.0.0.1:8081 (make demo) appears free.

Required (a miss is FAIL, and the command exits 1):
  go    on PATH, at least the go directive in go.mod
  git   on PATH

The version checked is the local SDK (GOTOOLCHAIN=local), the same rule the
Makefile uses. A local Go that meets go.mod but differs from the go-version
pin in .github/workflows/go.yml is a warning, not a failure.

Optional tools that docs, the Makefile, or workflows name are warnings when
missing. They are not required for build, test, or the synthetic demo.

Exit 0 when every required check passed. Exit 1 when a required check failed.
With --json, output one versioned JSON result; the default Demo port is also
a readiness gate (occupied or unknown exits 1). Optional tool warnings do
not block the source Demo. No remediation is applied and business
verification is not run.
EOF
}

setup_color() {
  color_pass=''
  color_warn=''
  color_fail=''
  color_reset=''
  if [[ -t 1 && -z "${NO_COLOR:-}" ]]; then
    color_pass=$'\033[32m'
    color_warn=$'\033[33m'
    color_fail=$'\033[31m'
    color_reset=$'\033[0m'
  fi
}

emit() {
  local status="$1"
  local hint="$2"
  local id="${3:?check ID required}"
  local code="${4:?check code required}"
  local required="${5:?required flag required}"
  local color=''
  [[ "$id" =~ ^[a-z0-9_]+$ && "$code" =~ ^[A-Z0-9_]+$ && ( "$required" == true || "$required" == false ) ]] || {
    printf 'internal: invalid check metadata\n' >&2
    exit 2
  }
  case "$status" in
    PASS) color="$color_pass" ;;
    WARN) color="$color_warn" ;;
    FAIL)
      color="$color_fail"
      failures=$((failures + 1))
      ;;
    *)
      printf 'internal: unknown status %s\n' "$status" >&2
      exit 2
      ;;
  esac
  if [[ "$json_mode" == true ]]; then
    # Output only fixed, validated metadata. Human hints can contain external
    # lines (tool versions/config); never serialize or execute those as JSON.
    local machine_status="${status,,}" remediation=""
    if [[ "$id" == listen_port ]]; then
      case "$code" in
        PORT_FREE) json_port_state=pass ;;
        PORT_IN_USE)
          json_port_state=blocked
          machine_status=fail
          remediation=',"remediation":{"id":"select-free-loopback-port","auto_apply":true,"scope":"current_demo_instance"}'
          ;;
        PORT_UNKNOWN) json_port_state=unknown; machine_status=unknown ;;
      esac
    fi
    local entry
    printf -v entry '{"id":"%s","status":"%s","code":"%s","required":%s%s}' "$id" "$machine_status" "$code" "$required" "$remediation"
    # Multiple invalid CI pin lines describe one check, not multiple outcomes.
    local existing
    for existing in "${json_checks[@]}"; do [[ "$existing" != "$entry" ]] || return 0; done
    json_checks+=("$entry")
  else
  printf '%s%s%s %s\n' "$color" "$status" "$color_reset" "$hint"
  fi
}

# Print the go directive from go.mod (the token after `go`), without a
# hardcoded version. tests/doctor sources this function.
doctor_go_mod_version() {
  local file="$1"
  local line version
  [[ -f "$file" ]] || return 1
  while IFS= read -r line || [[ -n "$line" ]]; do
    line="${line%$'\r'}"
    case "$line" in
      'go '[0-9]*)
        version="${line#go }"
        version="${version%%[[:space:]]*}"
        version="${version%$'\r'}"
        if [[ -n "$version" ]]; then
          printf '%s\n' "$version"
          return 0
        fi
        ;;
    esac
  done <"$file"
  return 1
}

# Print each go-version pin from a GitHub Actions workflow, one per line.
# tests/doctor sources this function.
doctor_workflow_go_pins() {
  local file="$1"
  local line value
  [[ -f "$file" ]] || return 1
  while IFS= read -r line || [[ -n "$line" ]]; do
    line="${line%$'\r'}"
    case "$line" in
      *go-version:*)
        value="${line#*go-version:}"
        value="${value#"${value%%[![:space:]]*}"}"
        value="${value%%#*}"
        value="${value%"${value##*[![:space:]]}"}"
        value="${value//\'/}"
        value="${value//\"/}"
        value="${value#"${value%%[![:space:]]*}"}"
        value="${value%"${value##*[![:space:]]}"}"
        if [[ -n "$value" ]]; then
          printf '%s\n' "$value"
        fi
        ;;
    esac
  done <"$file"
}

normalize_version() {
  local version="$1"
  local major minor patch
  if [[ ! "$version" =~ ^([0-9]+)\.([0-9]+)(\.([0-9]+))?$ ]]; then
    return 1
  fi
  major="${BASH_REMATCH[1]}"
  minor="${BASH_REMATCH[2]}"
  patch="${BASH_REMATCH[4]:-0}"
  printf '%s.%s.%s\n' "$major" "$minor" "$patch"
}

version_ge() {
  local left right
  local lmaj lmin lpat rmaj rmin rpat
  left="$(normalize_version "$1")" || return 1
  right="$(normalize_version "$2")" || return 1
  IFS=. read -r lmaj lmin lpat <<<"$left"
  IFS=. read -r rmaj rmin rpat <<<"$right"
  if ((10#$lmaj > 10#$rmaj)); then return 0; fi
  if ((10#$lmaj < 10#$rmaj)); then return 1; fi
  if ((10#$lmin > 10#$rmin)); then return 0; fi
  if ((10#$lmin < 10#$rmin)); then return 1; fi
  if ((10#$lpat > 10#$rpat)); then return 0; fi
  if ((10#$lpat < 10#$rpat)); then return 1; fi
  return 0
}

local_go_version() {
  local line
  line="$(go version 2>/dev/null)" || return 1
  if [[ "$line" =~ go([0-9]+\.[0-9]+(\.[0-9]+)?) ]]; then
    printf '%s\n' "${BASH_REMATCH[1]}"
    return 0
  fi
  return 1
}

check_go() {
  local gomod="$1"
  local workflow="$2"
  local minimum raw local_raw local_norm pins_raw pin norm first joined
  local -a pins=()
  local disagree=0

  if ! minimum="$(doctor_go_mod_version "$gomod")"; then
    emit FAIL "go.mod has no go directive; cannot tell the minimum Go version for build, test, and demo" go GO_MOD_DIRECTIVE_MISSING true
    return 0
  fi
  if ! raw="$(normalize_version "$minimum")"; then
    emit FAIL "go.mod go directive ${minimum} is not a major.minor[.patch] version" go GO_MOD_VERSION_INVALID true
    return 0
  fi
  minimum="$raw"

  if ! command -v go >/dev/null 2>&1; then
    emit FAIL "go not on PATH; required for build, test, and demo (go.mod minimum ${minimum}; local SDK only, GOTOOLCHAIN=local)" go GO_NOT_FOUND true
    return 0
  fi
  if ! local_raw="$(local_go_version)"; then
    emit FAIL "go is on PATH but its version could not be read; build, test, and demo need Go >= ${minimum} from go.mod" go GO_VERSION_UNKNOWN true
    return 0
  fi
  if ! local_norm="$(normalize_version "$local_raw")"; then
    emit FAIL "go version ${local_raw} could not be compared with go.mod minimum ${minimum}" go GO_VERSION_INVALID true
    return 0
  fi

  pins_raw=""
  if [[ -f "$workflow" ]]; then
    pins_raw="$(doctor_workflow_go_pins "$workflow")"
  fi
  if [[ -n "$pins_raw" ]]; then
    while IFS= read -r pin; do
      [[ -n "$pin" ]] || continue
      pins+=("$pin")
    done <<<"$pins_raw"
  fi

  first=""
  if [[ ${#pins[@]} -gt 0 ]]; then
    for pin in "${pins[@]}"; do
      if ! norm="$(normalize_version "$pin")"; then
        emit WARN "go CI pin ${pin} in .github/workflows/go.yml is not a numeric version; not compared" go_ci_pin_invalid GO_CI_PIN_INVALID false
        continue
      fi
      if [[ -z "$first" ]]; then
        first="$norm"
      elif [[ "$norm" != "$first" ]]; then
        disagree=1
      fi
    done
  fi

  if [[ -n "$first" && "$disagree" -eq 0 && "$local_norm" == "$first" ]]; then
    if version_ge "$local_norm" "$minimum"; then
      emit PASS "go ${local_norm} meets go.mod minimum ${minimum} and matches the CI pin in .github/workflows/go.yml (build, test, and demo; GOTOOLCHAIN=local)" go GO_OK true
    else
      emit FAIL "go ${local_norm} is older than go.mod minimum ${minimum} (build, test, and demo use GOTOOLCHAIN=local and do not download a toolchain)" go GO_VERSION_TOO_OLD true
    fi
    return 0
  fi

  if version_ge "$local_norm" "$minimum"; then
    emit PASS "go ${local_norm} meets go.mod minimum ${minimum} (build, test, and demo; GOTOOLCHAIN=local)" go GO_OK true
  else
    emit FAIL "go ${local_norm} is older than go.mod minimum ${minimum} (build, test, and demo use GOTOOLCHAIN=local and do not download a toolchain)" go GO_VERSION_TOO_OLD true
  fi

  if [[ ${#pins[@]} -eq 0 || -z "$first" ]]; then
    emit WARN "go CI pin was not found in .github/workflows/go.yml; local ${local_norm} was not compared to CI" go_ci_pin GO_CI_PIN_NOT_FOUND false
    return 0
  fi
  if [[ "$disagree" -eq 1 ]]; then
    joined="${pins[*]}"
    emit WARN "go CI pins in .github/workflows/go.yml disagree (${joined}); local ${local_norm} was not compared to one pin" go_ci_pin GO_CI_PINS_DISAGREE false
    return 0
  fi
  if [[ "$local_norm" != "$first" ]]; then
    emit WARN "go ${local_norm} differs from CI pin ${first} in .github/workflows/go.yml (local builds keep the SDK on PATH)" go_ci_pin GO_CI_PIN_MISMATCH false
  fi
}

check_git() {
  local version
  if ! command -v git >/dev/null 2>&1; then
    emit FAIL "git not on PATH; required to clone the repository and for Makefile VERSION and COMMIT" git GIT_NOT_FOUND true
    return 0
  fi
  version="$(git --version 2>/dev/null || true)"
  if [[ -n "$version" ]]; then
    emit PASS "git on PATH (${version})" git GIT_OK true
  else
    emit PASS "git on PATH" git GIT_OK true
  fi
}

# optional_tool <command> <why>
# tests/doctor reads each call and requires <command> to appear in docs/,
# the Makefile, or .github/workflows.
optional_tool() {
  local name="$1"
  local why="$2"
  if command -v "$name" >/dev/null 2>&1; then
    emit PASS "${name} on PATH; optional for ${why}" "tool_${name}" OPTIONAL_TOOL_PRESENT false
  else
    emit WARN "${name} not on PATH; optional for ${why}" "tool_${name}" OPTIONAL_TOOL_MISSING false
  fi
}

# Classify a loopback connect: open (listener), free (refused), or unknown.
demo_port_once() {
  local err status
  set +e
  err="$( { exec 3<>/dev/tcp/127.0.0.1/8081; } 2>&1 )"
  status=$?
  set -e
  if [[ "$status" -eq 0 ]]; then
    printf '%s\n' open
    return 0
  fi
  case "$err" in
    *[Rr]efused*)
      printf '%s\n' free
      ;;
    *)
      printf '%s\n' unknown
      ;;
  esac
}

demo_port_class() {
  local pid i line
  line="$(
    demo_port_once &
    pid=$!
    i=0
    while kill -0 "$pid" 2>/dev/null; do
      if [[ "$i" -ge 10 ]]; then
        kill "$pid" 2>/dev/null || true
        wait "$pid" 2>/dev/null || true
        printf '%s\n' unknown
        exit 0
      fi
      sleep 0.1
      i=$((i + 1))
    done
    wait "$pid" 2>/dev/null || true
  )"
  printf '%s\n' "${line%%$'\n'*}"
}

check_demo_port() {
  local class
  class="$(demo_port_class || true)"
  case "$class" in
    free)
      emit PASS "127.0.0.1:8081 appears free for make demo" listen_port PORT_FREE true
      ;;
    open)
      emit WARN "127.0.0.1:8081 is in use; make demo binds this address" listen_port PORT_IN_USE true
      ;;
    *)
      emit WARN "127.0.0.1:8081 probe not determinable; skipped" listen_port PORT_UNKNOWN true
      ;;
  esac
}

json_finish() {
  local overall="pass" separator="" entry
  if (( failures > 0 )) || [[ "$json_port_state" == blocked ]]; then
    overall=blocked
  elif [[ "$json_port_state" == unknown ]]; then
    overall=unknown
  fi
  printf '{"schema_version":"1.0","project":"ccp","target":"source-demo-default-port","overall":"%s","checks":[' "$overall"
  for entry in "${json_checks[@]}"; do
    printf '%s%s' "$separator" "$entry"
    separator=,
  done
  printf '],"business_verification":"not_run"}\n'
  [[ "$overall" == pass ]]
}

main() {
  local root gomod workflow script_path script_dir
  failures=0
  json_mode=false
  json_port_state=unknown
  json_checks=()

  if [[ $# -gt 1 ]]; then
    printf 'unknown argument: %s\n' "$2" >&2
    usage >&2
    return 2
  fi
  if [[ $# -eq 1 ]]; then
    case "$1" in
      --json)
        json_mode=true
        ;;
      --help | -h)
        usage
        return 0
        ;;
      *)
        printf 'unknown argument: %s\n' "$1" >&2
        usage >&2
        return 2
        ;;
    esac
  fi

  setup_color
  # Resolve the checkout in bash. dirname is not required, and a relative
  # path is based on the current directory before any cd.
  script_path="${BASH_SOURCE[0]}"
  case "$script_path" in
    /*) ;;
    *) script_path="${PWD}/${script_path}" ;;
  esac
  script_dir="${script_path%/*}"
  root="$(cd "${script_dir}/.." && pwd)"
  gomod="${root}/go.mod"
  workflow="${root}/.github/workflows/go.yml"
  check_go "$gomod" "$workflow"
  check_git
  optional_tool docker "Docker Demo (docs/operations/docker-demo.md) and local PostgreSQL validation (docs/operations/LOCAL-POSTGRES-VALIDATION.md)"
  optional_tool kind "Kueue smoke (docs/testing/KUEUE-INCLUSTER-READONLY.md and .github/workflows/kueue-kind-smoke.yml)"
  optional_tool kubectl "Kueue and inventory kind smoke (docs/testing/KUBEINVENTORY-KIND-L2.md and docs/testing/KUEUE-INCLUSTER-READONLY.md)"
  optional_tool psql "local PostgreSQL validation (docs/operations/LOCAL-POSTGRES-VALIDATION.md and .github/workflows/go.yml)"
  optional_tool node "React preview build (docs/operations/REACT-PREVIEW-BUNDLE.md, .github/workflows/react-console.yml)"
  optional_tool npm "React preview build (docs/operations/REACT-PREVIEW-BUNDLE.md, .github/workflows/react-console.yml)"
  check_demo_port
  if [[ "$json_mode" == true ]]; then
    if json_finish; then return 0; fi
    return 1
  fi
  if ((failures > 0)); then
    return 1
  fi
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  main "$@"
fi

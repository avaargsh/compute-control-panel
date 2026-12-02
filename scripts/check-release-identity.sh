#!/usr/bin/env bash
# Local release identity preflight only. No network, writes or publication.
set -euo pipefail
fail() { printf 'release identity rejected: %s\n' "$1" >&2; exit 1; }
[[ $# -eq 2 ]] || fail 'expected VERSION and full trusted source SHA'
version="$1"
expected="$2"
[[ "$version" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || fail 'expected vMAJOR.MINOR.PATCH'
[[ "$expected" =~ ^[0-9a-f]{40}$ ]] || fail 'expected full lowercase Git SHA'
head="$(git rev-parse --verify HEAD^{commit})" || fail 'missing HEAD'
main="$(git rev-parse --verify refs/remotes/origin/main^{commit})" || fail 'missing fetched origin/main'
tag="$(git rev-parse --verify "refs/tags/$version^{commit}")" || fail 'missing release tag'
[[ "$head" == "$expected" && "$main" == "$expected" && "$tag" == "$expected" ]] || fail 'HEAD, origin/main, tag and expected source must match'
status="$(git status --porcelain --untracked-files=all)" || fail 'cannot inspect checkout'
[[ -z "$status" ]] || fail 'checkout must be clean'
printf 'release_identity=PASS version=%s source_sha=%s production=false\n' "$version" "$expected"

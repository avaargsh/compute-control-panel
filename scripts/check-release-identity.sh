#!/usr/bin/env bash
# Local release identity preflight only. No network, writes or publication.
set -euo pipefail
fail() { printf 'release identity rejected: %s\n' "$1" >&2; exit 1; }
# PR preview parity is separate from tagged-release authorization. Both
# identities must already exist in the local checkout; never fetch here.
if [[ ${1:-} == --preview-tree ]]; then
  [[ $# -eq 3 ]] || fail 'expected preview source and tested commit SHA'
  source="$2"; tested="$3"
  [[ "$source" =~ ^[0-9a-f]{40}$ && "$tested" =~ ^[0-9a-f]{40}$ ]] || fail 'expected full lowercase Git SHAs'
  head="$(git rev-parse --verify HEAD^{commit})" || fail 'missing HEAD'
  [[ "$head" == "$tested" ]] || fail 'tested commit must match HEAD'
  [[ "$(git rev-parse --verify "$source^{commit}")" == "$source" ]] || fail 'missing preview source commit'
  source_tree="$(git rev-parse --verify "$source^{tree}")" || fail 'missing source tree'
  tested_tree="$(git rev-parse --verify "$tested^{tree}")" || fail 'missing tested tree'
  [[ "$source_tree" == "$tested_tree" ]] || fail 'preview source and tested trees differ'
  status="$(git status --porcelain --untracked-files=all)" || fail 'cannot inspect checkout'
  [[ -z "$status" ]] || fail 'checkout must be clean'
  printf 'preview_tree_identity=PASS source_sha=%s tested_sha=%s tree_sha=%s production=false\n' "$source" "$tested" "$source_tree"
  exit 0
fi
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

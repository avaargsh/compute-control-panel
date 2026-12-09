#!/usr/bin/env bash
set -euo pipefail
check="$(cd "$(dirname "$0")" && pwd)/check-release-identity.sh"
work="$(mktemp -d)"
trap 'rm -rf -- "$work"' EXIT
cd "$work"
git init -q
git -c user.name=Fixture -c user.email=fixture@example.invalid commit -q --allow-empty -m initial
source="$(git rev-parse HEAD)"
git update-ref refs/remotes/origin/main "$source"
git -c user.name=Fixture -c user.email=fixture@example.invalid tag -a v0.1.0 -m fixture
pass() {
  local output
  output="$(bash "$check" "$@")"
  [[ "$output" == "release_identity=PASS version=v0.1.0 source_sha=$source production=false" ]]
}
reject() {
  local output
  if output="$(bash "$check" "$@" 2>&1)"; then
    echo "unexpected acceptance: $*" >&2; exit 1
  fi
  [[ "$output" != *release_identity=PASS* ]]
}
pass v0.1.0 "$source"
reject v0.01.0 "$source"
reject v0.1.0-rc.1 "$source"
reject v0.1.0 HEAD
reject v0.2.0 "$source"
reject v0.1.0 "$source" extra
printf x > untracked
reject v0.1.0 "$source"
rm untracked
git -c user.name=Fixture -c user.email=fixture@example.invalid commit -q --allow-empty -m later
later="$(git rev-parse HEAD)"
reject v0.1.0 "$later"
git checkout -q --detach "$source"
git update-ref refs/remotes/origin/main "$later"
reject v0.1.0 "$source"
git update-ref refs/remotes/origin/main "$source"
git tag -f v0.1.0 "$later" >/dev/null
reject v0.1.0 "$source"
git tag -f v0.1.0 "$source" >/dev/null
git update-ref -d refs/remotes/origin/main
reject v0.1.0 "$source"
git update-ref refs/remotes/origin/main "$source"
pass v0.1.0 "$source"
printf 'release_identity_tests=PASS cases=12\n'
# Candidate parity accepts different commit IDs only for identical trees.
git -c user.name=Fixture -c user.email=fixture@example.invalid commit -q --allow-empty -m same-tree
tested="$(git rev-parse HEAD)"
tree="$(git rev-parse HEAD^{tree})"
preview_pass() {
  local output
  output="$(bash "$check" --preview-tree "$1" "$2")"
  [[ "$output" == "preview_tree_identity=PASS source_sha=$1 tested_sha=$2 tree_sha=$tree production=false" ]]
}
preview_reject() {
  local output
  if output="$(bash "$check" --preview-tree "$@" 2>&1)"; then
    echo "unexpected preview acceptance: $*" >&2; exit 1
  fi
  [[ "$output" != *preview_tree_identity=PASS* ]]
}
preview_pass "$source" "$tested"
preview_pass "$tested" "$tested"
preview_reject "$source" "$source" # not the checkout
preview_reject HEAD "$tested"
preview_reject "$source" HEAD
preview_reject "$(printf '%040d' 0)" "$tested"
preview_reject "$source" "$tested" extra
printf x > untracked
preview_reject "$source" "$tested"
rm untracked
printf 'changed\n' > change.txt
git add change.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm changed
changed="$(git rev-parse HEAD)"
preview_reject "$source" "$changed"
# A real two-parent merge of a source-only change preserves its tree;
# a base-only change added after divergence must not be silently shipped.
git checkout -qb preview-source "$source"
printf 'source\n' > source.txt; git add source.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm source
source_tip="$(git rev-parse HEAD)"
git checkout -qb preview-base "$source"
git -c user.name=Fixture -c user.email=fixture@example.invalid merge --no-ff -qm clean-merge "$source_tip"
tested="$(git rev-parse HEAD)"; tree="$(git rev-parse HEAD^{tree})"
preview_pass "$source_tip" "$tested"
git checkout -qb moved-base "$source"
printf 'base\n' > base.txt; git add base.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm base
git -c user.name=Fixture -c user.email=fixture@example.invalid merge --no-ff -qm divergent-merge "$source_tip"
tested="$(git rev-parse HEAD)"
preview_reject "$source_tip" "$tested"
printf 'preview_tree_identity_tests=PASS cases=11\n'

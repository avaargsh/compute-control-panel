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

#!/usr/bin/env bash
set -euo pipefail

# Disposable Linux DAC fixture only. No system accounts, grants or mounts.
[[ $(id -u) == 0 ]] || { echo 'root fixture required' >&2; exit 1; }
command -v setpriv >/dev/null
publisher=61001
reader_gid=61002
console=61003
outsider=61004
root=$(mktemp -d /tmp/ccp-grant-dac.XXXXXXXX)
trap 'rm -rf -- "$root"' EXIT
chmod 0755 "$root"
dir=$root/publisher
mkdir "$dir"
chown "$publisher:$reader_gid" "$dir"
chmod 0750 "$dir"
path=$dir/grant.json
run_as() {
    local uid=$1 gid=$2
    shift 2
    setpriv --reuid="$uid" --regid="$gid" --clear-groups --bounding-set=-all --inh-caps=-all --ambient-caps=-all --no-new-privs -- "$@"
}
pass() { printf 'PASS %s\n' "$1"; }
deny() {
    local name=$1
    shift
    if "$@" >/dev/null 2>&1; then printf 'FAIL %s\n' "$name" >&2; exit 1; fi
    pass "$name"
}
# The fixture content is not a valid CCP grant and cannot authorize a real read.
run_as "$publisher" "$reader_gid" bash -c 'umask 0027; printf old > "$1"' _ "$path"
[[ $(stat -c '%u:%g:%a' "$path") == "$publisher:$reader_gid:640" ]]
pass publisher_file_mode
run_as "$console" "$reader_gid" bash -c '
  test "$(id -u)" = "$1" && test "$(id -G)" = "$2" &&
  awk '\''/^(CapInh|CapPrm|CapEff|CapBnd|CapAmb):/ { if ($2 !~ /^0+$/) exit 1; n++ } /^NoNewPrivs:/ { if ($2 != 1) exit 1; n++ } END { if (n != 6) exit 1 }'\'' /proc/self/status
' _ "$console" "$reader_gid"
pass console_identity_no_capabilities
[[ $(run_as "$console" "$reader_gid" cat "$path") == old ]]
pass console_group_read
deny console_append run_as "$console" "$reader_gid" bash -c 'printf forged >> "$1"' _ "$path"
deny console_unlink run_as "$console" "$reader_gid" rm "$path"
deny console_chmod run_as "$console" "$reader_gid" chmod 0660 "$path"
deny console_create run_as "$console" "$reader_gid" touch "$dir/forged"
deny outsider_read run_as "$outsider" "$outsider" cat "$path"
run_as "$publisher" "$reader_gid" bash -c 'umask 0027; printf new > "$1.next"; mv -T "$1.next" "$1"' _ "$path"
[[ $(run_as "$console" "$reader_gid" cat "$path") == new ]]
pass atomic_replacement_visible
run_as "$publisher" "$reader_gid" rm "$path"
deny revoked_file_unreadable run_as "$console" "$reader_gid" cat "$path"
printf 'grant_dac_smoke=PASS cases=10 production=false\n'

#!/usr/bin/env bash
# Invoked only from the disposable kind acceptance after the archive browser test.
set -euo pipefail
test "${CCP_DISPOSABLE_KIND_SMOKE:-}" = 1
test "$#" = 4
work="$1"
api="$2"
revision="$3"
image="$4"
test "$(kubectl config current-context)" = kind-ccp-reader-helm-smoke
test "$(id -u)" != 0
umask 077
creds="$work/container-credentials"
mkdir -m 0700 "$creds"
for file in console.crt console.key admin.bcrypt ca.pem; do
  install -m 0600 "$work/$file" "$creds/$file"
done
install -m 0600 "$work/ccp-reader-a.token" "$creds/node.token"
# Mount only the dedicated credentials directory, not the admin kubeconfig.
args=(--network host --user "$(id -u):$(id -g)" --read-only --cap-drop ALL
      --security-opt no-new-privileges --mount "type=bind,src=$creds,dst=/credentials,readonly")
config=(-tls-cert /credentials/console.crt -tls-key /credentials/console.key
        -admin-user admin -admin-bcrypt-file /credentials/admin.bcrypt
        -tenant tenant-ci -project project-ci -cluster cluster-ci
        -kube-api "$api" -kube-ca /credentials/ca.pem -kube-token-file /credentials/node.token
        -gpu-resources nvidia.com/gpu)
status=0
docker run --rm "${args[@]}" "$image" -addr 0.0.0.0:18444 "${config[@]}" -check-config > "$work/container-deny.log" 2>&1 || status=$?
test "$status" = 1
grep -F 'console must bind explicitly to 127.0.0.1' "$work/container-deny.log"
docker run --rm "${args[@]}" "$image" -addr 127.0.0.1:18444 "${config[@]}" -check-node-source > "$work/container-source.log" 2>&1
grep -F 'physical_gpu_verified=false' "$work/container-source.log"
cid=''
cleanup() {
  local rc=$?
  trap - EXIT
  if [[ -n "$cid" ]]; then docker rm -f "$cid" >/dev/null || rc=1; fi
  exit "$rc"
}
trap cleanup EXIT
cid="$(docker run -d "${args[@]}" "$image" -addr 127.0.0.1:18444 "${config[@]}" -ui-enable)"
test "$(docker inspect --format '{{.HostConfig.ReadonlyRootfs}} {{.HostConfig.NetworkMode}} {{.Config.User}}' "$cid")" = "true host $(id -u):$(id -g)"
test "$(docker inspect --format '{{.HostConfig.Privileged}} {{json .HostConfig.CapDrop}}' "$cid")" = 'false ["ALL"]'
ready=false
for attempt in $(seq 1 60); do
  test "$(docker inspect --format '{{.State.Running}}' "$cid")" = true
  if curl --silent --fail --max-time 2 --cacert "$creds/console.crt" https://127.0.0.1:18444/ >/dev/null; then
    ready=true
    break
  fi
  sleep 1
done
test "$ready" = true
python3 scripts/console_container_api_smoke.py "$creds/console.crt" "$CCP_KIND_EXPECTED_NODE" "$CCP_KIND_EXPECTED_UID"
docker stop --time 10 "$cid" >/dev/null
test "$(docker inspect --format '{{.State.ExitCode}}' "$cid")" = 0
docker rm "$cid" >/dev/null
cid=''
printf 'console_container=PASS source_sha=%s kind=real nonroot=verified readonly=verified wildcard=denied tls=verified session=verified production=false\n' "$revision"

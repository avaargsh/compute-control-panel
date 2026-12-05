#!/usr/bin/env bash
# Accept only the already verified local React image and a new disposable kind.
set -Eeuo pipefail
test "${CCP_DISPOSABLE_KIND_SMOKE:-}" = 1
test "$#" = 3
test "$(id -u)" != 0 && test "$(id -g)" != 0
revision="$1"
image_id="$2"
output="$3"
[[ "$revision" =~ ^[0-9a-f]{40}$ && "$image_id" =~ ^sha256:[0-9a-f]{64}$ ]]
for tool in kind kubectl helm git docker python3 openssl base64 node curl timeout; do command -v "$tool" >/dev/null; done
cd "$(dirname "${BASH_SOURCE[0]}")/.."
test "$(git rev-parse --verify HEAD)" = "$revision"
image="ccp-react-preview:$revision"
test "$(docker image inspect --format '{{.Id}} {{.Config.User}} {{index .Config.Labels "org.opencontainers.image.revision"}}' "$image")" = "$image_id 65532:65532 $revision"
test -d "$output" && test -z "$(ls -A "$output")"
output="$(realpath "$output")"
umask 077
work="$(mktemp -d)"
export KUBECONFIG="$work/kubeconfig"
name=ccp-react-reader-helm-smoke
created=false
cid=''
cleanup() {
  rc=$?
  trap - EXIT
  if [[ -n "$cid" ]]; then docker rm -f "$cid" >/dev/null || rc=1; fi
  if [[ "$created" == true ]]; then kind delete cluster --name "$name" || rc=1; fi
  rm -rf "$work" || rc=1
  exit "$rc"
}
trap cleanup EXIT
if kind get clusters | grep -Fxq "$name"; then
  echo 'refusing existing kind cluster' >&2
  exit 2
fi
# Package the chart from the same committed source as the reloaded image.
git archive "$revision" charts/ccp-console-reader | tar -x -C "$work"
chart_dir="$work/charts/ccp-console-reader"
helm lint "$chart_dir"
helm package "$chart_dir" --destination "$output"
charts=("$output"/ccp-console-reader-*.tgz)
test "${#charts[@]}" = 1
chart="${charts[0]}"
test -f "$chart"
(cd "$output" && sha256sum "$(basename "$chart")" > "$(basename "$chart").sha256" && sha256sum -c "$(basename "$chart").sha256")
# Verify the package has exactly the reviewed RBAC chart, not a workload.
# Helm may reserialize Chart.yaml; compare the rendered manifests as well.
mkdir "$work/chart-package"
tar -xzf "$chart" -C "$work/chart-package"
for file in README.md values.yaml templates/reader.yaml; do
  cmp "$chart_dir/$file" "$work/chart-package/ccp-console-reader/$file"
done
helm template ccp-reader "$chart_dir" --namespace ccp-reader-a > "$work/source.yaml"
helm template ccp-reader "$chart" --namespace ccp-reader-a > "$work/packaged.yaml"
cmp "$work/source.yaml" "$work/packaged.yaml"
test "$(grep -c '^kind:' "$work/packaged.yaml")" = 3
for resource in ServiceAccount ClusterRole ClusterRoleBinding; do
  test "$(grep -Fxc "kind: $resource" "$work/packaged.yaml")" = 1
done
printf 'react_reader_chart=PASS source_sha=%s chart_sha256=%s image_id=%s resources=rbac_only production=false\n' "$revision" "$(sha256sum "$chart" | cut -d ' ' -f1)" "$image_id"
created=true
kind create cluster --name "$name" --image 'kindest/node:v1.34.0@sha256:7416a61b42b1662ca6ca89f02028ac133a309a2a30ba309614e8ec94d976dc5a' --wait 180s
test "$(kubectl config current-context)" = "kind-$name"
for ns in ccp-reader-a ccp-reader-b; do
  helm upgrade --install ccp-reader "$chart" --namespace "$ns" --create-namespace --atomic --wait
  kubectl -n "$ns" create token ccp-reader-reader --duration=10m > "$work/$ns.token"
  test -s "$work/$ns.token"
done
kubectl -n ccp-reader-a create token ccp-reader-reader --duration=15m > "$work/rotated.token"
test -s "$work/rotated.token"
if cmp -s "$work/rotated.token" "$work/ccp-reader-a.token"; then
  echo 'rotated token must differ' >&2; exit 1
fi
kubectl -n ccp-reader-a create serviceaccount denied-reader
kubectl -n ccp-reader-a create token denied-reader --duration=10m > "$work/denied.token"
test -s "$work/denied.token"
creds="$work/credentials"
mkdir -m 0700 "$creds"
kubectl config view --raw --minify -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | base64 --decode > "$creds/ca.pem"
api="$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')"
[[ "$api" == https://127.0.0.1:* ]]
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=ccp-react-reader-ci \
  -addext subjectAltName=IP:127.0.0.1 -keyout "$creds/console.key" -out "$creds/console.crt" >/dev/null 2>&1
# Public test-only verifier for browser-fixture-password, as in embedded-smoke.
printf '%s\n' '$2a$10$xdkK0y76s18Ev4RnidufHuBkjJjCZwHloFJWlXt82hqf6S0zjlE96' > "$creds/admin.bcrypt"
install -m 0600 "$work/ccp-reader-a.token" "$creds/node.token"
args=(--pull never --network host --user "$(id -u):$(id -g)" --read-only --cap-drop ALL
      --security-opt no-new-privileges --mount "type=bind,src=$creds,dst=/credentials,readonly")
config=(-addr 127.0.0.1:18445 -ui-react -tls-cert /credentials/console.crt -tls-key /credentials/console.key
        -admin-user admin -admin-bcrypt-file /credentials/admin.bcrypt -tenant tenant-ci -project project-ci
        -cluster cluster-ci -kube-api "$api" -kube-ca /credentials/ca.pem
        -kube-token-file /credentials/node.token -gpu-resources nvidia.com/gpu)
docker run --rm "${args[@]}" "$image_id" "${config[@]}" -check-node-source > "$work/preflight.log" 2>&1
grep -E 'nodes=[1-9][0-9]*([[:space:]]|$)' "$work/preflight.log"
grep -F 'physical_gpu_verified=false' "$work/preflight.log"
install -m 0600 "$work/denied.token" "$creds/node.token"
status=0
docker run --rm "${args[@]}" "$image_id" "${config[@]}" -check-node-source > "$work/denied.log" 2>&1 || status=$?
test "$status" = 1
grep -Eq 'reason_code=SOURCE_PERMISSION([[:space:]]|$)' "$work/denied.log"
install -m 0600 "$work/ccp-reader-a.token" "$creds/node.token"
cid="$(docker run -d "${args[@]}" "$image_id" "${config[@]}")"
docker inspect "$cid" | python3 -c '
import json, sys
c, = json.load(sys.stdin)
h = c["HostConfig"]
assert c["Image"] == sys.argv[1] and c["Config"]["User"] == sys.argv[2]
assert h["ReadonlyRootfs"] and h["NetworkMode"] == "host" and not h["Privileged"]
assert h["CapDrop"] == ["ALL"]
assert any(x in ("no-new-privileges", "no-new-privileges:true") for x in h["SecurityOpt"])
assert [(m["Type"], m["Source"], m["Destination"], m["RW"]) for m in c["Mounts"]] == [("bind", sys.argv[3], "/credentials", False)]
' "$image_id" "$(id -u):$(id -g)" "$creds"
ready=false
for attempt in $(seq 1 60); do
  test "$(docker inspect --format '{{.State.Running}}' "$cid")" = true
  if curl --silent --fail --max-time 2 --cacert "$creds/console.crt" https://127.0.0.1:18445/ >/dev/null; then
    ready=true
    break
  fi
  sleep 1
done
test "$ready" = true
pin="$(openssl x509 -in "$creds/console.crt" -pubkey -noout | openssl pkey -pubin -outform DER | openssl dgst -sha256 -binary | base64 -w0)"
chrome="$(command -v google-chrome || command -v chromium)"
timeout 300s node web/tests/reader-helm-smoke.mjs "$chrome" "$pin" "$work" "$chart"
docker stop --time 10 "$cid" >/dev/null
test "$(docker inspect --format '{{.State.ExitCode}}' "$cid")" = 0
docker rm "$cid" >/dev/null
cid=''
# Verify the uninstalled identity's actual original rotated credential fails
# closed (not just the impersonation decision). No token bytes enter logs.
install -m 0600 "$work/rotated.token" "$creds/node.token"
status=0
docker run --rm "${args[@]}" "$image_id" "${config[@]}" -check-node-source > "$work/revoked.log" 2>&1 || status=$?
test "$status" = 1
grep -Eq 'reason_code=SOURCE_(AUTHENTICATION|PERMISSION)([[:space:]]|$)' "$work/revoked.log"
if grep -F 'Node source read verified' "$work/revoked.log"; then exit 1; fi
printf 'react_reader_helm=PASS source_sha=%s image_id=%s kind=real lifecycle=install,upgrade,rollback,uninstall rbac=node_list_only releases=isolated revoked=verified production=false\n' "$revision" "$image_id"

#!/usr/bin/env bash
# Real Helm lifecycle and least-privilege RBAC in a disposable cluster only.
set -Eeuo pipefail
test "${CCP_DISPOSABLE_KIND_SMOKE:-}" = 1
umask 077
for tool in kind kubectl helm git go make python3 openssl base64 node curl timeout docker; do command -v "$tool" >/dev/null; done
cd "$(dirname "${BASH_SOURCE[0]}")/.."
revision="$(git rev-parse --verify HEAD)"
[[ "$revision" =~ ^[0-9a-f]{40}$ ]]
work="$(mktemp -d)"
chmod 0700 "$work"
export KUBECONFIG="$work/kubeconfig"
name="ccp-reader-helm-smoke"
image="kindest/node:v1.34.0@sha256:7416a61b42b1662ca6ca89f02028ac133a309a2a30ba309614e8ec94d976dc5a"
created=false
console_image="ccp-console:ci-$revision"
image_created=false
console_pid=''
cleanup() {
  rc=$?
  trap - EXIT
  if [[ -n "$console_pid" ]]; then kill "$console_pid" 2>/dev/null || true; wait "$console_pid" 2>/dev/null || true; fi
  if [[ "$created" == true ]]; then kind delete cluster --name "$name" || rc=1; fi
  if [[ "$image_created" == true ]]; then docker image rm "$console_image" >/dev/null || rc=1; fi
  rm -rf "$work" || rc=1
  exit "$rc"
}
trap cleanup EXIT
if kind get clusters | grep -Fxq "$name"; then
  echo 'refusing existing kind cluster' >&2
  exit 2
fi
# Use a clean tracked source archive; no private working files enter the build.
if docker image inspect "$console_image" >/dev/null 2>&1; then
  echo 'refusing to overwrite an existing Console image' >&2
  exit 2
fi
git archive "$revision" | docker build -f Dockerfile.console --build-arg "CCP_SOURCE_REVISION=$revision" \
  --build-arg SOURCE_DATE_EPOCH=0 -t "$console_image" -
image_created=true
test "$(docker image inspect --format '{{.Config.User}} {{index .Config.Labels "org.opencontainers.image.revision"}}' "$console_image")" = "65532:65532 $revision"
test "$(docker run --rm --network none "$console_image" --version)" = "ccp-console $revision (commit $revision, built 1970-01-01T00:00:00Z)"
created=true
kind create cluster --name "$name" --image "$image" --wait 180s
test "$(kubectl config current-context)" = "kind-$name"
# Exercise the same packaged bytes as a new local preview consumer.
make package
archive="dist/ccp-candidate-$revision-linux-$(go env GOARCH).tar.gz"
mkdir -m 0700 "$work/install"
python3 -B scripts/verify-candidate.py --expect-source "$revision" --extract-to "$work/install" "$archive"
bundle="$work/install/$(basename "$archive" .tar.gz)"
console_bin="$bundle/bin/ccp-console"
build_date="$(date -u -d "@$(git show -s --format=%ct "$revision")" '+%Y-%m-%dT%H:%M:%SZ')"
test "$("$console_bin" --version)" = "ccp-console candidate-$revision (commit $revision, built $build_date)"
chart="$bundle/charts/ccp-console-reader"
for file in charts/ccp-console-reader/Chart.yaml \
  charts/ccp-console-reader/values.yaml \
  charts/ccp-console-reader/README.md \
  charts/ccp-console-reader/templates/reader.yaml; do cmp "$file" "$bundle/$file"; done
printf 'console_reader_bundle=PASS source_sha=%s binary=verified_archive chart=verified_archive production=false\n' "$revision"
helm version --short
helm lint "$chart"
release=ccp-reader
account="$release-reader"
for ns in ccp-reader-a ccp-reader-b; do
  helm upgrade --install "$release" "$chart" --namespace "$ns" --create-namespace --atomic --wait
done
allow_list() {
  local ns="$1"
  test "$(kubectl auth can-i list nodes --as="system:serviceaccount:$ns:$account")" = yes
}
deny() {
  local ns="$1" verb="$2" resource="$3"
  local answer status=0
  answer="$(kubectl auth can-i "$verb" "$resource" --as="system:serviceaccount:$ns:$account" --all-namespaces)" || status=$?
  test "$status" = 1 && test "$answer" = no
}
check_scope() {
  local ns="$1"
  allow_list "$ns"
  test "$(kubectl -n "$ns" get sa "$account" -o jsonpath='{.automountServiceAccountToken}')" = false
  for verb in get watch create update patch delete; do deny "$ns" "$verb" nodes; done
  for resource in pods secrets deployments; do deny "$ns" list "$resource"; done
}
check_scope ccp-reader-a
check_scope ccp-reader-b

# Exercise the real Console reader, not just an impersonated RBAC decision.
# All credentials stay in the disposable, private workspace.
kubectl config view --raw --minify -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | base64 --decode > "$work/ca.pem"
api="$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')"
[[ "$api" == https://* ]]
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=ccp-reader-helm-ci \
  -addext subjectAltName=IP:127.0.0.1 -keyout "$work/console.key" -out "$work/console.crt" >/dev/null 2>&1
# Existing public test-only verifier; no browser login or listener is started.
printf '%s\n' '$2b$10$w64uM29GvAguxtq4nQ0.MuJBL21L7TZtfweGLrB07cEnfC2.y1ag6' > "$work/admin.bcrypt"
for ns in ccp-reader-a ccp-reader-b; do
  kubectl -n "$ns" create token "$account" --duration=10m > "$work/$ns.token"
  test -s "$work/$ns.token"
done
kubectl -n ccp-reader-a create serviceaccount denied-reader
kubectl -n ccp-reader-a create token denied-reader --duration=10m > "$work/denied.token"
console_source() {
  "$console_bin" -addr 127.0.0.1:8443 -tls-cert "$work/console.crt" \
    -tls-key "$work/console.key" -admin-user admin -admin-bcrypt-file "$work/admin.bcrypt" \
    -tenant tenant-ci -project project-ci -cluster cluster-ci \
    -kube-api "$api" -kube-ca "$work/ca.pem" -kube-token-file "$1" \
    -gpu-resources nvidia.com/gpu -check-node-source > "$work/source.log" 2>&1
}
require_source() {
  if ! console_source "$1"; then cat "$work/source.log" >&2; return 1; fi
  grep -E 'nodes=[1-9][0-9]*([[:space:]]|$)' "$work/source.log"
  grep -F 'physical_gpu_verified=false' "$work/source.log"
}
require_denied_source() {
  local status=0
  console_source "$1" || status=$?
  test "$status" = 1
  grep -F "reason_code=$2" "$work/source.log"
  if grep -F 'Node source read verified' "$work/source.log"; then return 1; fi
}
require_source "$work/ccp-reader-a.token"
require_source "$work/ccp-reader-b.token"
require_denied_source "$work/denied.token" SOURCE_PERMISSION
# Start the existing local-only Console; reuse the browser CDP harness.
chrome="$(command -v google-chrome || command -v chromium)"
test -n "$chrome"
node -e 'if (typeof WebSocket !== "function") process.exit(1)'
node --check cmd/ccp-console/browser_smoke.cjs
cp "$work/ccp-reader-a.token" "$work/browser.token"
export CCP_KIND_BROWSER_WORK="$work"
export CCP_KIND_EXPECTED_NODE="$(kubectl get nodes -o jsonpath='{.items[0].metadata.name}')"
export CCP_KIND_EXPECTED_UID="$(kubectl get nodes -o jsonpath='{.items[0].metadata.uid}')"
test -n "$CCP_KIND_EXPECTED_NODE" && test -n "$CCP_KIND_EXPECTED_UID"
pin="$(openssl x509 -in "$work/console.crt" -pubkey -noout | openssl pkey -pubin -outform DER | openssl dgst -sha256 -binary | base64 -w0)"
"$console_bin" -addr 127.0.0.1:18443 -tls-cert "$work/console.crt" \
  -tls-key "$work/console.key" -admin-user admin -admin-bcrypt-file "$work/admin.bcrypt" \
  -tenant tenant-ci -project project-ci -cluster cluster-ci \
  -kube-api "$api" -kube-ca "$work/ca.pem" -kube-token-file "$work/browser.token" \
  -gpu-resources nvidia.com/gpu -ui-enable > "$work/console.log" 2>&1 &
console_pid=$!
ready=false
for attempt in $(seq 1 60); do
  kill -0 "$console_pid"
  if grep -F 'console HTTPS listener bound' "$work/console.log" >/dev/null && \
    curl --silent --fail --max-time 2 --cacert "$work/console.crt" https://127.0.0.1:18443/ >/dev/null; then
    ready=true
    break
  fi
  sleep 1
done
test "$ready" = true
timeout 150s node cmd/ccp-console/browser_smoke.cjs "$chrome" https://127.0.0.1:18443 "$pin" --real-kind-reader
kill "$console_pid"
wait "$console_pid"
console_pid=''
bash scripts/console_container_kind_acceptance.sh "$work" "$api" "$revision" "$console_image"
# Exercise upgrade on the installed identity without changing privileges.
uid="$(kubectl -n ccp-reader-a get sa "$account" -o jsonpath='{.metadata.uid}')"
helm upgrade "$release" "$chart" --namespace ccp-reader-a --atomic --wait
test "$(kubectl -n ccp-reader-a get sa "$account" -o jsonpath='{.metadata.uid}')" = "$uid"
check_scope ccp-reader-a
require_source "$work/ccp-reader-a.token"
# Issue a second token into the same private file and re-check source.
kubectl -n ccp-reader-a create token "$account" --duration=15m > "$work/rotated.token"
test -s "$work/rotated.token"
mv "$work/rotated.token" "$work/ccp-reader-a.token"
require_source "$work/ccp-reader-a.token"
helm uninstall "$release" --namespace ccp-reader-a --wait
test -z "$(kubectl -n ccp-reader-a get sa "$account" --ignore-not-found -o name)"
for resource in clusterrole clusterrolebinding; do
  test -z "$(kubectl get "$resource" "ccp-reader-a.$release.ccp-node-reader" --ignore-not-found -o name)"
done
deny ccp-reader-a list nodes
# The authorizer may observe deletion before the authenticator cache expires.
# Require a real credential rejection, never accept an unrelated source error.
revoked=false
for attempt in $(seq 1 30); do
  status=0
  console_source "$work/ccp-reader-a.token" || status=$?
  if [[ "$status" == 1 ]] && grep -Eq 'reason_code=SOURCE_(AUTHENTICATION|PERMISSION)([[:space:]]|$)' "$work/source.log"; then
    revoked=true
    break
  fi
  if [[ "$status" != 0 ]]; then cat "$work/source.log" >&2; exit 1; fi
  sleep 2
done
test "$revoked" = true
check_scope ccp-reader-b
require_source "$work/ccp-reader-b.token"
helm uninstall "$release" --namespace ccp-reader-b --wait
test -z "$(kubectl -n ccp-reader-b get sa "$account" --ignore-not-found -o name)"
for resource in clusterrole clusterrolebinding; do
  test -z "$(kubectl get "$resource" "ccp-reader-b.$release.ccp-node-reader" --ignore-not-found -o name)"
done
deny ccp-reader-b list nodes
printf 'console_reader_token=PASS source_sha=%s kind=real source=console_preflight token=issued,rotated,revoked denied=verified survivor=verified listener=none physical_gpu_verified=false\n' "$revision"
printf 'console_reader_helm=PASS source_sha=%s kind=real lifecycle=install,upgrade,uninstall rbac=node_list_only releases=isolated production=false\n' "$revision"

#!/usr/bin/env bash
# Real Helm lifecycle and least-privilege RBAC in a disposable cluster only.
set -Eeuo pipefail
test "${CCP_DISPOSABLE_KIND_SMOKE:-}" = 1
for tool in kind kubectl helm git; do command -v "$tool" >/dev/null; done
cd "$(dirname "${BASH_SOURCE[0]}")/.."
revision="$(git rev-parse --verify HEAD)"
[[ "$revision" =~ ^[0-9a-f]{40}$ ]]
work="$(mktemp -d)"
chmod 0700 "$work"
export KUBECONFIG="$work/kubeconfig"
name="ccp-reader-helm-smoke"
image="kindest/node:v1.34.0@sha256:7416a61b42b1662ca6ca89f02028ac133a309a2a30ba309614e8ec94d976dc5a"
created=false
cleanup() {
  rc=$?
  trap - EXIT
  if [[ "$created" == true ]]; then kind delete cluster --name "$name" || rc=1; fi
  rm -rf "$work" || rc=1
  exit "$rc"
}
trap cleanup EXIT
if kind get clusters | grep -Fxq "$name"; then
  echo 'refusing existing kind cluster' >&2
  exit 2
fi
created=true
kind create cluster --name "$name" --image "$image" --wait 180s
test "$(kubectl config current-context)" = "kind-$name"
chart=charts/ccp-console-reader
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
# Exercise upgrade on the installed identity without changing privileges.
uid="$(kubectl -n ccp-reader-a get sa "$account" -o jsonpath='{.metadata.uid}')"
helm upgrade "$release" "$chart" --namespace ccp-reader-a --atomic --wait
test "$(kubectl -n ccp-reader-a get sa "$account" -o jsonpath='{.metadata.uid}')" = "$uid"
check_scope ccp-reader-a
helm uninstall "$release" --namespace ccp-reader-a --wait
test -z "$(kubectl -n ccp-reader-a get sa "$account" --ignore-not-found -o name)"
for resource in clusterrole clusterrolebinding; do
  test -z "$(kubectl get "$resource" "ccp-reader-a.$release.ccp-node-reader" --ignore-not-found -o name)"
done
deny ccp-reader-a list nodes
check_scope ccp-reader-b
helm uninstall "$release" --namespace ccp-reader-b --wait
test -z "$(kubectl -n ccp-reader-b get sa "$account" --ignore-not-found -o name)"
for resource in clusterrole clusterrolebinding; do
  test -z "$(kubectl get "$resource" "ccp-reader-b.$release.ccp-node-reader" --ignore-not-found -o name)"
done
deny ccp-reader-b list nodes
printf 'console_reader_helm=PASS source_sha=%s kind=real lifecycle=install,upgrade,uninstall rbac=node_list_only releases=isolated production=false\n' "$revision"

#!/usr/bin/env bash
# Invoked only after the parent smoke creates a disposable Kind cluster.
set -Eeuo pipefail
[[ "${CCP_DISPOSABLE_KIND_SMOKE:-}" == 1 && $# == 2 ]] || exit 2
node="$1"
pod="$2"
[[ "$node" == ccp-kueue-smoke-control-plane && "$(kubectl config current-context)" == kind-ccp-kueue-smoke && -n "$pod" ]] || exit 2
[[ "$(kind get nodes --name ccp-kueue-smoke)" == "$node" ]] || exit 2
uid="$(kubectl get node "$node" -o jsonpath='{.metadata.uid}')"
ip="$(kubectl get node "$node" -o jsonpath='{.status.addresses[?(@.type=="InternalIP")].address}')"
[[ -n "$uid" && "$ip" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]] || exit 2
umask 077
dir="$(mktemp -d)"
trap 'rm -rf "$dir"' EXIT
kubectl create namespace ccp-identity-smoke
kubectl apply -f - <<YAML
apiVersion: v1
kind: ServiceAccount
metadata: {name: observer, namespace: ccp-identity-smoke}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: ccp-identity-smoke-node}
rules:
- apiGroups: [""]
  resources: [nodes]
  resourceNames: ["$node"]
  verbs: [get]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: ccp-identity-smoke-node}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: ccp-identity-smoke-node}
subjects:
- {kind: ServiceAccount, name: observer, namespace: ccp-identity-smoke}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: ccp-identity-smoke-pods, namespace: kube-system}
rules:
- apiGroups: [""]
  resources: [pods]
  verbs: [list]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: ccp-identity-smoke-pods, namespace: kube-system}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: ccp-identity-smoke-pods}
subjects:
- {kind: ServiceAccount, name: observer, namespace: ccp-identity-smoke}
YAML
sa=system:serviceaccount:ccp-identity-smoke:observer
[[ "$(kubectl auth can-i get "nodes/$node" --as="$sa")" == yes ]]
[[ "$(kubectl auth can-i list pods -n kube-system --as="$sa")" == yes ]]
[[ "$(kubectl auth can-i get nodes/not-granted --as="$sa")" == no ]]
[[ "$(kubectl auth can-i list nodes --as="$sa")" == no ]]
[[ "$(kubectl auth can-i list pods -n default --as="$sa")" == no ]]
for verb in create update patch delete; do
  [[ "$(kubectl auth can-i "$verb" pods -n kube-system --as="$sa")" == no ]]
  [[ "$(kubectl auth can-i "$verb" "nodes/$node" --as="$sa")" == no ]]
done
kubectl -n ccp-identity-smoke create token observer --duration=10m > "$dir/token"
kubectl config view --raw --minify -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | base64 --decode > "$dir/ca.pem"
[[ -s "$dir/token" && -s "$dir/ca.pem" ]]
CGO_ENABLED=0 GOOS=linux go test -c -o "$dir/probe" ./internal/provider
# Stream only the probe and short-lived, scoped credential into the running
# disposable node. Never log the credential or use the administrator kubeconfig.
tar -C "$dir" -cf - probe token ca.pem | docker exec -i \
  --env CCP_TEST_DISPOSABLE_IDENTITY=1 --env "CCP_IDENTITY_API=https://$ip:6443" \
  --env "CCP_IDENTITY_NODE=$node" --env "CCP_IDENTITY_NODE_UID=$uid" \
  --env "CCP_IDENTITY_POD=$pod" "$node" /bin/sh -eu -c '
    umask 077
    stage="$(mktemp -d /usr/local/bin/ccp-identity.XXXXXX)"
    trap '\''rm -rf "$stage"'\'' EXIT
    tar -xf - -C "$stage"
    chmod 0700 "$stage/probe"
    export CCP_IDENTITY_CA="$stage/ca.pem" CCP_IDENTITY_TOKEN="$stage/token"
    "$stage/probe" -test.v -test.timeout=45s -test.run "^TestKindScopedPodResourcesIdentity$"
  ' | tee "$dir/probe.log"
grep -Eq '^--- PASS: TestKindScopedPodResourcesIdentity ' "$dir/probe.log"

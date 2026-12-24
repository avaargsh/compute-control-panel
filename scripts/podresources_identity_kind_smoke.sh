#!/usr/bin/env bash
# Invoked only after the parent smoke creates a disposable Kind cluster.
set -Eeuo pipefail
[[ "${CCP_DISPOSABLE_KIND_SMOKE:-}" == 1 && ( $# == 2 || $# == 5 ) ]] || exit 2
node="$1"
pod="$2"
fixture=ccp-identity-smoke
scope=kube-system
test_name=TestKindScopedPodResourcesIdentity
test_pattern="$test_name"
artifacts=(probe token ca.pem)
pod_uid="${3:-}"
container="${4:-}"
claim="${5:-}"
if [[ $# == 5 ]]; then
  [[ -n "$pod_uid" && -n "$container" && -n "$claim" ]] || exit 2
  fixture=ccp-identity-dra-smoke
  scope=ccp-kueue-smoke
  test_name=TestKindScopedPodResourcesDRAIdentity
  test_pattern='(TestKindScopedPodResourcesDRAIdentity|TestKindConsoleGPUReferenceTLS|TestKindInstalledConsoleGPUReferences)'
fi
[[ "$node" == ccp-kueue-smoke-control-plane && "$(kubectl config current-context)" == kind-ccp-kueue-smoke && -n "$pod" ]] || exit 2
[[ "$(kind get nodes --name ccp-kueue-smoke)" == "$node" ]] || exit 2
uid="$(kubectl get node "$node" -o jsonpath='{.metadata.uid}')"
ip="$(kubectl get node "$node" -o jsonpath='{.status.addresses[?(@.type=="InternalIP")].address}')"
[[ -n "$uid" && "$ip" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]] || exit 2
if [[ $# == 5 ]]; then
  # A synthetic extended-resource quantity exercises Node.status; the real
  # kubelet claim below still comes only from the simulated DRA driver.
  kubectl patch node "$node" --subresource=status --type=merge \
    -p '{"status":{"capacity":{"ccp-smoke.example/gpu":"2"},"allocatable":{"ccp-smoke.example/gpu":"1"}}}'
fi
umask 077
dir="$(mktemp -d)"
trap 'rm -rf "$dir"' EXIT
kubectl create namespace "$fixture"
kubectl apply -f - <<YAML
apiVersion: v1
kind: ServiceAccount
metadata: {name: observer, namespace: $fixture}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: $fixture-node}
rules:
- apiGroups: [""]
  resources: [nodes]
  resourceNames: ["$node"]
  verbs: [get]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: $fixture-node}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: $fixture-node}
subjects:
- {kind: ServiceAccount, name: observer, namespace: $fixture}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: $fixture-pods, namespace: $scope}
rules:
- apiGroups: [""]
  resources: [pods]
  verbs: [list]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: $fixture-pods, namespace: $scope}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: $fixture-pods}
subjects:
- {kind: ServiceAccount, name: observer, namespace: $fixture}
YAML
sa="system:serviceaccount:$fixture:observer"
[[ "$(kubectl auth can-i get "nodes/$node" --as="$sa")" == yes ]]
[[ "$(kubectl auth can-i list pods -n "$scope" --as="$sa")" == yes ]]
[[ "$(kubectl auth can-i get nodes/not-granted --as="$sa")" == no ]]
[[ "$(kubectl auth can-i list nodes --as="$sa")" == no ]]
[[ "$(kubectl auth can-i list pods -n default --as="$sa")" == no ]]
for verb in create update patch delete; do
  [[ "$(kubectl auth can-i "$verb" pods -n "$scope" --as="$sa")" == no ]]
  [[ "$(kubectl auth can-i "$verb" "nodes/$node" --as="$sa")" == no ]]
done
kubectl -n "$fixture" create token observer --duration=10m > "$dir/token"
kubectl config view --raw --minify -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | base64 --decode > "$dir/ca.pem"
[[ -s "$dir/token" && -s "$dir/ca.pem" ]]
CGO_ENABLED=0 GOOS=linux go test -c -o "$dir/probe" ./internal/provider
CGO_ENABLED=0 GOOS=linux go build -o "$dir/compute-control-panel" ./cmd/compute-control-panel
artifacts+=(compute-control-panel)
if [[ $# == 5 ]]; then
  # Separate list-only identity for the installed Console's inventory reader.
  kubectl apply -f - <<YAML
apiVersion: v1
kind: ServiceAccount
metadata: {name: inventory, namespace: $fixture}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: $fixture-inventory}
rules:
- apiGroups: [""]
  resources: [nodes]
  verbs: [list]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: $fixture-inventory}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: $fixture-inventory}
subjects:
- {kind: ServiceAccount, name: inventory, namespace: $fixture}
YAML
  inventory_sa="system:serviceaccount:$fixture:inventory"
  [[ "$(kubectl auth can-i list nodes --as="$inventory_sa")" == yes ]]
  [[ "$(kubectl auth can-i get "nodes/$node" --as="$inventory_sa")" == no ]]
  [[ "$(kubectl auth can-i list pods -n "$scope" --as="$inventory_sa")" == no ]]
  kubectl -n "$fixture" create token inventory --duration=10m > "$dir/inventory.token"
  [[ -s "$dir/inventory.token" ]]
  CGO_ENABLED=0 GOOS=linux go build -o "$dir/ccp-console" ./cmd/ccp-console
  artifacts+=(ccp-console inventory.token)
  if [[ "${CCP_IDENTITY_REQUIRE_REACT:-0}" == 1 ]]; then
    test -s web/dist/live.html
    CGO_ENABLED=0 GOOS=linux go build -tags ccp_react -o "$dir/ccp-console-react" ./cmd/ccp-console
    artifacts+=(ccp-console-react)
  fi
fi
# Stream only the probe, optional executable and short-lived scoped credentials into the running
# disposable node. Never log the credential or use the administrator kubeconfig.
tar -C "$dir" -cf - "${artifacts[@]}" | docker exec -i \
  --env CCP_TEST_DISPOSABLE_IDENTITY=1 --env "CCP_IDENTITY_REQUIRE_REACT=${CCP_IDENTITY_REQUIRE_REACT:-0}" \
  --env "CCP_IDENTITY_API=https://$ip:6443" \
  --env "CCP_IDENTITY_NODE=$node" --env "CCP_IDENTITY_NODE_UID=$uid" \
  --env "CCP_IDENTITY_POD=$pod" --env "CCP_IDENTITY_NAMESPACE=$scope" \
  --env "CCP_IDENTITY_POD_UID=$pod_uid" --env "CCP_IDENTITY_CONTAINER=$container" \
  --env "CCP_IDENTITY_CLAIM=$claim" "$node" /bin/sh -eu -c '
    umask 077
    stage="$(mktemp -d /usr/local/bin/ccp-identity.XXXXXX)"
    trap '\''rm -rf "$stage"'\'' EXIT
    tar -xf - -C "$stage"
    chmod 0700 "$stage/probe"
    export CCP_IDENTITY_CA="$stage/ca.pem" CCP_IDENTITY_TOKEN="$stage/token"
    if [ -f "$stage/compute-control-panel" ]; then
      chmod 0700 "$stage/compute-control-panel"
      export CCP_IDENTITY_CONTROL_PLANE="$stage/compute-control-panel"
    fi
    if [ -f "$stage/ccp-console" ]; then
      chmod 0700 "$stage/ccp-console"
      export CCP_IDENTITY_CONSOLE="$stage/ccp-console" CCP_IDENTITY_INVENTORY_TOKEN="$stage/inventory.token"
    fi
    # Go test temporary probe scripts must use the private executable staging
    # directory; Kind may mount /tmp with noexec. Keep the mount unchanged.
    TMPDIR="$stage" "$stage/probe" -test.v -test.timeout=90s -test.run "^$1$"
    if [ "$CCP_IDENTITY_REQUIRE_REACT" = 1 ] && [ -n "$CCP_IDENTITY_CLAIM" ]; then
      test -f "$stage/ccp-console-react"
      chmod 0700 "$stage/ccp-console-react"
      export CCP_IDENTITY_CONSOLE="$stage/ccp-console-react" CCP_IDENTITY_REACT=1
      TMPDIR="$stage" "$stage/probe" -test.v -test.timeout=90s -test.run "^TestKindInstalledConsoleGPUReferences$"
    fi
  ' ccp-identity "$test_pattern" | tee "$dir/probe.log"
grep -Eq "^--- PASS: $test_name " "$dir/probe.log"
if [[ $# == 2 ]]; then
  grep -Fq 'PASS: TestKindScopedPodResourcesIdentity/PinnedNodeNVIDIA ' "$dir/probe.log"
  grep -Fq 'node_nvidia_observation=PASS node_api=real-kind native_fixture=cpu host_attested=false capacity_authority=false' "$dir/probe.log"
  grep -Fq 'installed_node_nvidia_observation=PASS node_api=real-kind native_fixture=cpu host_attested=false capacity_authority=false' "$dir/probe.log"
fi
if [[ $# == 5 ]]; then
  grep -Fq 'PASS: TestKindScopedPodResourcesDRAIdentity/ScopedNodeReferenceReader ' "$dir/probe.log"
  grep -Fq 'PASS: TestKindScopedPodResourcesDRAIdentity/InstalledScopedNodeGPU ' "$dir/probe.log"
  grep -Fq 'installed_scoped_node_gpu=PASS node_api=real-kind podresources=real-kubelet dra=simulated native_fixture=cpu host_attested=false capacity_authority=false' "$dir/probe.log"
  grep -Fq 'installed_scoped_node_gpu_html=PASS node_api=real-kind podresources=real-kubelet dra=simulated native_fixture=cpu scope_denial=verified socket_denial=verified physical_gpu=false' "$dir/probe.log"
  grep -Eq '^--- PASS: TestKindConsoleGPUReferenceTLS ' "$dir/probe.log"
  grep -Eq '^--- PASS: TestKindInstalledConsoleGPUReferences ' "$dir/probe.log"
  grep -Fq 'installed_console_gpu_references=PASS podresources=real-kubelet dra=simulated no_capacity_authority=true' "$dir/probe.log"
  grep -Fq 'console_gpu_reference_tls=PASS podresources=real-kubelet dra=simulated no_capacity_authority=true' "$dir/probe.log"
  if [[ "${CCP_IDENTITY_REQUIRE_REACT:-0}" == 1 ]]; then
    grep -Fq 'installed_react_console_gpu_references=PASS podresources=real-kubelet dra=simulated no_capacity_authority=true' "$dir/probe.log"
  fi
fi

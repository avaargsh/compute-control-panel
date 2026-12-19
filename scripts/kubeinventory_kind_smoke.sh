#!/usr/bin/env bash
# Real Kubernetes Node inventory acceptance in a disposable kind cluster.
# L2 proof only: no GPU device, DRA claim or physical allocation evidence.
set -Eeuo pipefail

if [[ "${CCP_DISPOSABLE_KIND_SMOKE:-}" != "1" ]]; then
  echo "CCP_DISPOSABLE_KIND_SMOKE=1 is required" >&2
  exit 2
fi
for tool in kind kubectl go git base64; do
  command -v "$tool" >/dev/null || { echo "required tool unavailable: $tool" >&2; exit 2; }
done

source_commit="$(git rev-parse --verify HEAD)"
[[ "$source_commit" =~ ^[a-f0-9]{40}$ ]] || { echo "invalid source HEAD" >&2; exit 2; }
printf 'CCP inventory L2 source SHA: %s\n' "$source_commit"

dir="$(mktemp -d)"
chmod 0700 "$dir"
export KUBECONFIG="$dir/kubeconfig"
name="ccp-inventory-smoke"
namespace="ccp-inventory-smoke"
image="kindest/node:v1.34.0@sha256:7416a61b42b1662ca6ca89f02028ac133a309a2a30ba309614e8ec94d976dc5a"
created=false

cleanup() {
  status=$?
  trap - EXIT
  if [[ "$created" == true ]]; then
    kind delete cluster --name "$name" >/dev/null 2>&1 || true
  fi
  rm -rf "$dir"
  exit "$status"
}
trap cleanup EXIT

# The integration suite must never run against an existing user's cluster.
if kind get clusters | grep -Fxq "$name"; then
  echo "refusing to reuse an existing kind cluster" >&2
  exit 2
fi
created=true
kind create cluster --name "$name" --image "$image" --wait 180s
[[ "$(kubectl config current-context)" == "kind-$name" ]] || {
  echo "unexpected Kubernetes context" >&2; exit 2;
}

kubectl create namespace "$namespace"
kubectl apply -f - <<YAML
apiVersion: v1
kind: ServiceAccount
metadata:
  name: inventory-allowed
  namespace: $namespace
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: inventory-denied
  namespace: $namespace
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: ccp-inventory-smoke-node-list
rules:
- apiGroups: [""]
  resources: ["nodes"]
  verbs: ["list"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: ccp-inventory-smoke-node-list
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: ccp-inventory-smoke-node-list
subjects:
- kind: ServiceAccount
  name: inventory-allowed
  namespace: $namespace
YAML

# Lease GET uses a DIFFERENT minimally privileged SA. The existing Node list
# identity remains list-only so its acceptance and RBAC contract do not change.
node_name="$(kubectl get nodes -o jsonpath='{.items[0].metadata.name}')"
[[ -n "$node_name" ]] || { echo "kind Node name missing" >&2; exit 1; }
node_uid="$(kubectl get node "$node_name" -o jsonpath='{.metadata.uid}')"
[[ -n "$node_uid" ]] || { echo "kind Node UID missing" >&2; exit 1; }
# Independently capture the kube-system Namespace UID from the freshly created
# admin context. The runtime Lease SA needs no additional Namespace RBAC.
cluster_uid="$(kubectl get namespace kube-system -o jsonpath='{.metadata.uid}')"
[[ -n "$cluster_uid" ]] || { echo "kind cluster UID pin missing" >&2; exit 1; }
kubectl -n "$namespace" create serviceaccount inventory-lease-allowed
lease_sa="system:serviceaccount:$namespace:inventory-lease-allowed"
# Check the actual authorizer before adding the named Lease GET grant.
[[ "$(kubectl auth can-i get leases.coordination.k8s.io/"$node_name" --as="$lease_sa" -n kube-node-lease)" == "no" ]] || { echo "Lease GET was granted before fixture Role" >&2; exit 1; }
kubectl apply -f - <<YAML
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: ccp-inventory-smoke-lease-node-list
rules:
- apiGroups: [""]
  resources: ["nodes"]
  verbs: ["list"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: ccp-inventory-smoke-lease-node-list
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: ccp-inventory-smoke-lease-node-list
subjects:
- kind: ServiceAccount
  name: inventory-lease-allowed
  namespace: $namespace
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: ccp-inventory-smoke-pinned-lease-get
  namespace: kube-node-lease
rules:
- apiGroups: ["coordination.k8s.io"]
  resources: ["leases"]
  resourceNames: ["$node_name"]
  verbs: ["get"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: ccp-inventory-smoke-pinned-lease-get
  namespace: kube-node-lease
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: ccp-inventory-smoke-pinned-lease-get
subjects:
- kind: ServiceAccount
  name: inventory-lease-allowed
  namespace: $namespace
YAML

# The only positive resource grants are Node LIST and one exact Lease GET.
[[ "$(kubectl auth can-i list nodes --as="$lease_sa")" == "yes" ]] || { echo "Node list grant missing" >&2; exit 1; }
[[ "$(kubectl auth can-i get leases/"$node_name" --as="$lease_sa" -n kube-node-lease)" == "yes" ]] || { echo "Lease GET grant missing" >&2; exit 1; }
[[ "$(kubectl auth can-i get nodes/"$node_name" --as="$lease_sa")" == "no" ]] || { echo "Lease SA unexpectedly allowed to GET nodes" >&2; exit 1; }
[[ "$(kubectl auth can-i list leases --as="$lease_sa" -n kube-node-lease)" == "no" ]] || { echo "Lease SA unexpectedly allowed to list leases" >&2; exit 1; }
[[ "$(kubectl auth can-i get leases.coordination.k8s.io/"$node_name" --as="$lease_sa" -n default)" == "no" ]] || { echo "Lease GET escaped namespace fence" >&2; exit 1; }
[[ "$(kubectl auth can-i get leases.coordination.k8s.io/"$node_name-not-granted" --as="$lease_sa" -n kube-node-lease)" == "no" ]] || { echo "Lease GET escaped resourceName fence" >&2; exit 1; }
[[ "$(kubectl auth can-i get leases.coordination.k8s.io/"$node_name" --as="system:serviceaccount:$namespace:inventory-allowed" -n kube-node-lease)" == "no" ]] || { echo "list-only identity gained Lease GET" >&2; exit 1; }
[[ "$(kubectl auth can-i get leases.coordination.k8s.io/"$node_name" --as="system:serviceaccount:$namespace:inventory-denied" -n kube-node-lease)" == "no" ]] || { echo "denied identity gained Lease GET" >&2; exit 1; }
for verb in watch create update patch delete; do
  [[ "$(kubectl auth can-i "$verb" nodes --as="$lease_sa")" == "no" ]] || { echo "Lease SA has unexpected Node privilege: $verb" >&2; exit 1; }
  [[ "$(kubectl auth can-i "$verb" leases.coordination.k8s.io --as="$lease_sa" -n kube-node-lease)" == "no" ]] || { echo "Lease SA has unexpected broad Lease privilege: $verb" >&2; exit 1; }
done
# Broad permission denial alone does not exclude a resourceName-restricted
# mutation grant. Explicitly test the exact observed object as well.
for verb in watch update patch delete; do
  [[ "$(kubectl auth can-i "$verb" nodes/"$node_name" --as="$lease_sa")" == "no" ]] || { echo "Lease SA has named Node privilege: $verb" >&2; exit 1; }
  [[ "$(kubectl auth can-i "$verb" leases.coordination.k8s.io/"$node_name" --as="$lease_sa" -n kube-node-lease)" == "no" ]] || { echo "Lease SA has named Lease privilege: $verb" >&2; exit 1; }
done

allow="system:serviceaccount:$namespace:inventory-allowed"
deny="system:serviceaccount:$namespace:inventory-denied"

# Inspect the *real* authorizer. List is the only resource privilege granted.
[[ "$(kubectl auth can-i list nodes --as="$allow")" == "yes" ]] || {
  echo "positive list grant missing" >&2; exit 1;
}
[[ "$(kubectl auth can-i list nodes --as="$deny")" == "no" ]] || {
  echo "negative list grant unexpectedly present" >&2; exit 1;
}
for verb in get watch create update patch delete; do
  [[ "$(kubectl auth can-i "$verb" nodes --as="$allow")" == "no" ]] || {
    echo "inventory-allowed unexpectedly has $verb node permission" >&2; exit 1;
  }
done
for verb in create update patch delete; do
  [[ "$(kubectl auth can-i "$verb" pods --as="$allow" -n "$namespace")" == "no" ]] || {
    echo "inventory-allowed unexpectedly has $verb pod permission" >&2; exit 1;
  }
done

# TokenRequest credentials are short-lived. Never display or commit their bytes.
umask 077
kubectl -n "$namespace" create token inventory-allowed --duration=10m > "$dir/allow.token"
kubectl -n "$namespace" create token inventory-denied --duration=10m > "$dir/deny.token"
kubectl -n "$namespace" create token inventory-lease-allowed --duration=10m > "$dir/lease-allow.token"
kubectl config view --raw --minify -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | base64 --decode > "$dir/ca.pem"
server="$(kubectl config view --raw --minify -o jsonpath='{.clusters[0].cluster.server}')"
[[ "$server" == https://* && -s "$dir/ca.pem" && -s "$dir/allow.token" && -s "$dir/deny.token" ]] || {
  echo "missing HTTPS server, CA or requested SA token" >&2; exit 1;
}

CCP_KIND_INVENTORY_SMOKE=1 \
CCP_KIND_API_SERVER="$server" \
CCP_KIND_CA_FILE="$dir/ca.pem" \
CCP_KIND_ALLOWED_TOKEN_FILE="$dir/allow.token" \
CCP_KIND_DENIED_TOKEN_FILE="$dir/deny.token" \
CCP_KIND_LEASE_TOKEN_FILE="$dir/lease-allow.token" \
CCP_KIND_LEASE_NODE="$node_name" \
CCP_KIND_LEASE_NODE_UID="$node_uid" \
GOTOOLCHAIN=local \
  go test -count=1 -timeout=3m -run '^TestKind(InventoryLeastPrivilege|NodeLeaseUIDPinnedRead)$' -v ./internal/kubeinventory

# Optional for local runs; hosted workflow always enables joint acceptance.
if [[ "${CCP_KIND_HOST_LIVENESS_SMOKE:-}" == "1" ]]; then
  [[ -n "${DATABASE_URL:-}" ]] || { echo "disposable DATABASE_URL required" >&2; exit 2; }
  CCP_KIND_API_SERVER="$server" \
  CCP_KIND_CA_FILE="$dir/ca.pem" \
  CCP_KIND_LEASE_TOKEN_FILE="$dir/lease-allow.token" \
  CCP_KIND_DENIED_TOKEN_FILE="$dir/deny.token" \
  CCP_KIND_LEASE_NODE="$node_name" \
  CCP_KIND_LEASE_NODE_UID="$node_uid" \
  GOTOOLCHAIN=local \
    go test -count=1 -timeout=3m -run '^TestKindHostLivenessPostgres$' -v ./internal/store/postgres | tee "$dir/host-liveness.log"
  grep -F -- '--- PASS: TestKindHostLivenessPostgres' "$dir/host-liveness.log"
  grep -F -- 'kind_host_inventory_authorized_read=PASS postgres=real kubelet=real project=restricted no_route=empty foreign=denied route=bound host_revocation=denied route_revocation=empty physical_gpu=false' "$dir/host-liveness.log"
  grep -F -- 'kind_host_inventory_projection=PASS postgres=real kubelet=real fields=10 foreign_scope=denied foreign_project=denied expiry=denied revoked_read=denied physical_gpu=false' "$dir/host-liveness.log"
  grep -F -- 'kind_pool_host_receipt=PASS postgres=real kubelet=real gpu_inventory=fixture physical_capacity=false' "$dir/host-liveness.log"
  grep -F -- 'kind_pool_persisted_authority=PASS postgres=real kubelet=real grant=restricted signer=database gpu_inventory=fixture physical_capacity=false' "$dir/host-liveness.log"
  grep -F -- 'kind_pool_reader_preflight=PASS postgres=real host_routes=required' "$dir/host-liveness.log"
  if grep -F -- '--- SKIP:' "$dir/host-liveness.log"; then
    echo "joint Host liveness acceptance was skipped" >&2
    exit 1
  fi
  printf 'verified_joint_host_liveness_source_sha=%s\n' "$source_commit"
  # Exercise the actual mTLS HTTP projection with the same real kind API,
  # independent service directory login, writer, observer and pool grant login.
  [[ -n "${CCP_KIND_POOL_IDENTITY_DSN:-}" ]] || { echo "disposable Pool identity DSN required" >&2; exit 2; }
  [[ "$(kubectl get namespace kube-system -o jsonpath='{.metadata.uid}')" == "$cluster_uid" ]] || { echo "kind cluster pin changed" >&2; exit 1; }
  CCP_KIND_API_SERVER="$server" \
  CCP_KIND_CA_FILE="$dir/ca.pem" \
  CCP_KIND_LEASE_TOKEN_FILE="$dir/lease-allow.token" \
  CCP_KIND_DENIED_TOKEN_FILE="$dir/deny.token" \
  CCP_KIND_LEASE_NODE="$node_name" \
  CCP_KIND_LEASE_NODE_UID="$node_uid" \
  CCP_KIND_CLUSTER_UID="$cluster_uid" \
  GOTOOLCHAIN=local \
    go test -count=1 -timeout=3m -run '^TestKindComputePoolHTTP$' -v ./internal/httpapi | tee "$dir/pool-http.log"
  grep -F -- '--- PASS: TestKindComputePoolHTTP' "$dir/pool-http.log"
  grep -F -- 'kind_pool_http=PASS mtls=1.3 postgres=real api=https cluster_uid=pinned signed_file=real unknown_identity=denied no_route=uncovered route=covered rbac=denied token_restore=covered host_revocation=denied route_revocation=uncovered gpu_inventory=fixture physical_capacity=false' "$dir/pool-http.log"
  grep -F -- 'kind_host_inventory_http=PASS mtls=1.3 postgres=real kubelet=real unknown_identity=denied no_route=empty route=bound rbac=denied token_restore=bound host_revocation=denied route_revocation=empty physical_gpu=false' "$dir/pool-http.log"
  if grep -F -- '--- SKIP:' "$dir/pool-http.log"; then
    echo "joint Pool HTTP acceptance was skipped" >&2
    exit 1
  fi
  [[ "$(kubectl get namespace kube-system -o jsonpath='{.metadata.uid}')" == "$cluster_uid" ]] || { echo "kind cluster pin changed" >&2; exit 1; }
  printf 'verified_joint_pool_http_source_sha=%s\n' "$source_commit"
fi

echo "L2 Kubernetes Node list and UID-bound Lease GET, scoped RBAC accepted for $source_commit"
echo "No GPU device plugin, device allocation or L3 hardware evidence was tested"

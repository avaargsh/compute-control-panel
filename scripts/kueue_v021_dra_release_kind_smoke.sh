#!/usr/bin/env bash
# Called only from the fresh v0.21 disposable Kind test. Simulated DRA, not GPU.
set -Eeuo pipefail
[[ "${CCP_DISPOSABLE_KIND_SMOKE:-}" == 1 && $# == 2 ]] || {
  echo "explicit disposable v0.21 fixture required" >&2; exit 2;
}
name="$1"
dir="$2"
[[ "$name" =~ ^ccp-kueue-v21-[0-9]+-[0-9]+$ &&
   "${KUBECONFIG:-}" == "$dir/kubeconfig" && -f "$KUBECONFIG" &&
   -x "$dir/queue-candidate.test" &&
   "$(kubectl config current-context)" == "kind-$name" ]] || {
  echo "refusing non-disposable v0.21 context" >&2; exit 2;
}
ns=ccp-kueue-v21-dra
queue=ccp-v21-dra
job=ccp-dra-job
template=ccp-example-gpu
fail() {
  local rc=$?
  echo "v0.21 simulated DRA release fixture failed: $rc" >&2
  kubectl --request-timeout=10s -n "$ns" get job,pod,workload,resourceclaim -o wide >&2 || true
  kubectl --request-timeout=10s -n kueue-system logs deploy/kueue-controller-manager --tail=40 >&2 || true
  return "$rc"
}
trap fail ERR
wait_for() {
  local description="$1"; shift
  for _ in $(seq 1 90); do
    if "$@"; then return 0; fi
    sleep 2
  done
  echo "timed out: $description" >&2
  return 1
}

# Distinct device-count and synthetic-capacity mappings; the latter is
# used only by the subsequent unplaced quota fixture.
# Refuse to overwrite any existing resources configuration.
cfg="$(kubectl -n kueue-system get configmap kueue-manager-config -o json |
  jq -er '.data["controller_manager_config.yaml"]')"
[[ "$cfg" == *"apiVersion: config.kueue.x-k8s.io/v1beta2"* ]] || exit 1
if grep -Eq '^resources:' <<< "$cfg"; then
  echo "existing resources block; refusing overwrite" >&2; exit 1
fi
cfg+=$'\nresources:\n  deviceClassMappings:\n  - name: example.com/gpu\n    deviceClassNames:\n    - gpu.example.com\n  - name: ccp.example.com/memory\n    deviceClassNames:\n    - ccp-capacity.example.com\n    sources:\n    - capacity:\n        name: ccp-capacity.example.com/memory\n        driver: ccp-capacity.example.com\n        deviceSelector:\n          cel:\n            expression: "device.driver == \'ccp-capacity.example.com\'"\n'
kubectl -n kueue-system patch configmap kueue-manager-config --type merge \
  -p "$(jq -cn --arg cfg "$cfg" '{data:{"controller_manager_config.yaml":$cfg}}')"
kubectl -n kueue-system rollout restart deploy/kueue-controller-manager
kubectl -n kueue-system rollout status deploy/kueue-controller-manager --timeout=240s
kubectl create namespace "$ns"
bash scripts/dra_example_kind_smoke.sh setup-kueue-v21 "$name" "$dir"
kubectl -n "$ns" get resourceclaimtemplate "$template" -o name
cat > "$dir/v21-dra-queues.yaml" <<YAML
apiVersion: kueue.x-k8s.io/v1beta2
kind: ResourceFlavor
metadata: {name: $queue}
---
apiVersion: kueue.x-k8s.io/v1beta2
kind: ClusterQueue
metadata: {name: $queue}
spec:
  namespaceSelector:
    matchLabels: {kubernetes.io/metadata.name: $ns}
  resourceGroups:
  - coveredResources: [cpu, memory, example.com/gpu]
    flavors:
    - name: $queue
      resources:
      - {name: cpu, nominalQuota: '1'}
      - {name: memory, nominalQuota: '1Gi'}
      - {name: example.com/gpu, nominalQuota: '1'}
---
apiVersion: kueue.x-k8s.io/v1beta2
kind: LocalQueue
metadata: {name: $queue, namespace: $ns}
spec: {clusterQueue: $queue}
YAML
queues_ready=false
for _ in $(seq 1 30); do
  if kubectl --request-timeout=20s apply -f "$dir/v21-dra-queues.yaml" >"$dir/v21-dra-queues.out" 2>"$dir/v21-dra-queues.err"; then
    queues_ready=true
    break
  fi
  cat "$dir/v21-dra-queues.err" >&2
  grep -Eq 'failed calling webhook|conversion webhook|connect: connection refused|no endpoints available' "$dir/v21-dra-queues.err" || exit 1
  sleep 2
done
[[ "$queues_ready" == true ]] || exit 1

kubectl apply -f - <<YAML
apiVersion: batch/v1
kind: Job
metadata:
  name: $job
  namespace: $ns
  annotations:
    compute-control-panel.io/tenant-id: tenant-a
    compute-control-panel.io/workload-id: workload-dra
    compute-control-panel.io/desired-generation: '7'
  labels:
    kueue.x-k8s.io/queue-name: $queue
spec:
  parallelism: 1
  completions: 1
  template:
    spec:
      restartPolicy: Never
      containers:
      - name: consumer
        image: ubuntu:24.04
        command: [sh, -c, 'env | sort; sleep 900']
        resources:
          requests: {cpu: 100m, memory: 32Mi}
          claims: [{name: gpu}]
      resourceClaims:
      - name: gpu
        resourceClaimTemplateName: $template
YAML
uid="$(kubectl -n "$ns" get job "$job" -o jsonpath='{.metadata.uid}')"
[[ -n "$uid" ]] || exit 1
workloads() {
  kubectl --request-timeout=10s get --raw "/apis/kueue.x-k8s.io/v1beta2/namespaces/$ns/workloads"
}
admitted() {
  workloads | jq -e --arg uid "$uid" --arg queue "$queue" '
    [.items[] | select(any(.metadata.ownerReferences[]?; .kind == "Job" and .uid == $uid))
     | select(.status.admission.clusterQueue == $queue and
              any(.status.conditions[]?; .type == "Admitted" and .status == "True") and
              any(.status.conditions[]?; .type == "QuotaReserved" and .status == "True") and
              (.status.admission.podSetAssignments | length == 1) and
              (.status.admission.podSetAssignments[0].resourceUsage["example.com/gpu"] | tostring) == "1")] |
    length == 1' >/dev/null
}
pod_ready() {
  kubectl --request-timeout=10s -n "$ns" get pods -l "batch.kubernetes.io/controller-uid=$uid" -o json |
    jq -e '[.items[] | select(any(.status.conditions[]?; .type == "Ready" and .status == "True"))] | length == 1' >/dev/null
}
wait_for "v1beta2 logical DRA device-count quota" admitted
wait_for "simulated DRA Job Pod ready" pod_ready
workload="$(workloads | jq -ce --arg uid "$uid" '
  [.items[] | select(any(.metadata.ownerReferences[]?; .kind == "Job" and .uid == $uid))] |
  if length == 1 then .[0] else empty end')"
workload_uid="$(jq -er '.metadata.uid' <<< "$workload")"
workload_name="$(jq -er '.metadata.name' <<< "$workload")"
pod="$(kubectl -n "$ns" get pods -l "batch.kubernetes.io/controller-uid=$uid" -o json |
  jq -ce 'if (.items | length) == 1 then .items[0] else empty end')"
pod_uid="$(jq -er '.metadata.uid' <<< "$pod")"
pod_name="$(jq -er '.metadata.name' <<< "$pod")"
node="$(jq -er '.spec.nodeName' <<< "$pod")"
claim_name="$(jq -er --arg template "$template" '
 select((.spec.resourceClaims | length) == 1 and .spec.resourceClaims[0].name == "gpu" and
  .spec.resourceClaims[0].resourceClaimTemplateName == $template and
  (.status.resourceClaimStatuses | length) == 1 and .status.resourceClaimStatuses[0].name == "gpu")
 | .status.resourceClaimStatuses[0].resourceClaimName' <<< "$pod")"
[[ -n "$claim_name" && "$claim_name" != "$template" ]] || exit 1
claim="$(kubectl -n "$ns" get resourceclaim "$claim_name" -o json)"
claim_uid="$(jq -er '.metadata.uid' <<< "$claim")"
jq -e --arg uid "$pod_uid" --arg pod "$pod_name" '
  (.status.reservedFor | length == 1) and .status.reservedFor[0].uid == $uid and .status.reservedFor[0].name == $pod and
  (.status.allocation.devices.results | length == 1) and
  .status.allocation.devices.results[0].request == "gpu" and
  .status.allocation.devices.results[0].driver == "gpu.example.com" and
  (.status.allocation.devices.results[0].shareID // "") == ""' <<< "$claim" >/dev/null
pool="$(jq -er '.status.allocation.devices.results[0].pool' <<< "$claim")"
device="$(jq -er '.status.allocation.devices.results[0].device' <<< "$claim")"
# Independent simulated ResourceSlice and kubelet/CDI injection checks.
kubectl get resourceslices -o json | jq -e --arg pool "$pool" --arg device "$device" --arg node "$node" '
 [.items[] | select(.spec.driver == "gpu.example.com" and .spec.pool.name == $pool and
  .spec.nodeName == $node and any(.spec.devices[]?; .name == $device))] | length == 1' >/dev/null
container_log="$(kubectl --request-timeout=20s -n "$ns" logs "$pod_name" -c consumer)"
grep -Eq '^GPU_DEVICE_[0-9]+=' <<< "$container_log"
echo "PASS: v0.21 logical quota, simulated DRA allocation and mock CDI injection"

# A separate minimally scoped ServiceAccount. Capture is through the CCP
# reader; admin status is used only for test identity pins, not release proof.
kubectl apply -f - <<YAML
apiVersion: v1
kind: ServiceAccount
metadata: {name: dra-release-reader, namespace: $ns}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: dra-release-reader, namespace: $ns}
rules:
- apiGroups: [batch]
  resources: [jobs]
  resourceNames: [$job]
  verbs: [get]
- apiGroups: ['']
  resources: [pods]
  resourceNames: [$pod_name]
  verbs: [get]
- apiGroups: ['']
  resources: [pods]
  verbs: [list]
- apiGroups: [kueue.x-k8s.io]
  resources: [workloads]
  resourceNames: [$workload_name]
  verbs: [get]
- apiGroups: [kueue.x-k8s.io]
  resources: [workloads]
  verbs: [list]
- apiGroups: [kueue.x-k8s.io]
  resources: [localqueues]
  resourceNames: [$queue]
  verbs: [get]
- apiGroups: [resource.k8s.io]
  resources: [resourceclaims]
  resourceNames: [$claim_name]
  verbs: [get]
- apiGroups: [resource.k8s.io]
  resources: [resourceclaims]
  verbs: [list]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: dra-release-reader, namespace: $ns}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: dra-release-reader}
subjects:
- {kind: ServiceAccount, name: dra-release-reader, namespace: $ns}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: ccp-v21-dra-release-reader}
rules:
- apiGroups: [kueue.x-k8s.io]
  resources: [clusterqueues]
  resourceNames: [$queue]
  verbs: [get]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: ccp-v21-dra-release-reader}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: ccp-v21-dra-release-reader}
subjects:
- {kind: ServiceAccount, name: dra-release-reader, namespace: $ns}
YAML
sa="system:serviceaccount:$ns:dra-release-reader"
[[ "$(kubectl auth can-i get resourceclaims.resource.k8s.io/"$claim_name" --as="$sa" -n "$ns")" == yes ]] || exit 1
[[ "$(kubectl auth can-i get resourceclaims.resource.k8s.io/other --as="$sa" -n "$ns" || true)" == no ]] || exit 1
[[ "$(kubectl auth can-i list resourceclaims.resource.k8s.io --as="$sa" -n "$ns")" == yes ]] || exit 1
for resource in pods workloads.kueue.x-k8s.io resourceclaims.resource.k8s.io; do
  [[ "$(kubectl auth can-i list "$resource" --as="$sa" -n "$ns")" == yes ]] || exit 1
  [[ "$(kubectl auth can-i list "$resource" --as="$sa" -n default || true)" == no ]] || exit 1
done
[[ "$(kubectl auth can-i get clusterqueues.kueue.x-k8s.io/"$queue" --as="$sa")" == yes ]] || exit 1
[[ "$(kubectl auth can-i get clusterqueues.kueue.x-k8s.io/ccp-v21 --as="$sa" || true)" == no ]] || exit 1
[[ "$(kubectl auth can-i list clusterqueues.kueue.x-k8s.io --as="$sa" || true)" == no ]] || exit 1
for resource in jobs.batch pods workloads.kueue.x-k8s.io localqueues.kueue.x-k8s.io resourceclaims.resource.k8s.io; do
  for verb in create update patch delete; do
    [[ "$(kubectl auth can-i "$verb" "$resource" --as="$sa" -n "$ns" || true)" == no ]] || exit 1
  done
done
for verb in create update patch delete; do
  [[ "$(kubectl auth can-i "$verb" clusterqueues.kueue.x-k8s.io/"$queue" --as="$sa" || true)" == no ]] || exit 1
done
(
  umask 077
  kubectl --request-timeout=20s -n "$ns" create token dra-release-reader --duration=20m > "$dir/dra-release.token"
)
export CCP_KUEUE_V21_DRA_TOKEN="$dir/dra-release.token"
export CCP_KUEUE_V21_DRA_JOB_UID="$uid" CCP_KUEUE_V21_DRA_WORKLOAD_UID="$workload_uid"
export CCP_KUEUE_V21_DRA_POD_NAME="$pod_name" CCP_KUEUE_V21_DRA_POD_UID="$pod_uid"
export CCP_KUEUE_V21_DRA_NODE="$node" CCP_KUEUE_V21_DRA_CLAIM_NAME="$claim_name" CCP_KUEUE_V21_DRA_CLAIM_UID="$claim_uid"
export CCP_KUEUE_V21_DRA_POOL="$pool" CCP_KUEUE_V21_DRA_DEVICE="$device"
CCP_KUEUE_V21_DRA_LQ_UID="$(kubectl -n "$ns" get localqueue "$queue" -o jsonpath='{.metadata.uid}')"
CCP_KUEUE_V21_DRA_CQ_UID="$(kubectl get clusterqueue "$queue" -o jsonpath='{.metadata.uid}')"
export CCP_KUEUE_V21_DRA_LQ_UID CCP_KUEUE_V21_DRA_CQ_UID
export CCP_KUEUE_V21_DRA_PRIOR="$dir/v21-dra-prior.json"
dra_candidate() {
  CCP_KUEUE_V21_DRA_PHASE="$1" "$dir/queue-candidate.test" \
    -test.run '^TestKueueV1Beta2DRAReleaseKind$' -test.v -test.timeout=90s
}
dra_candidate capture
[[ "$(kubectl --request-timeout=10s -n "$ns" get job "$job" -o jsonpath='{.metadata.uid}')" == "$uid" ]] || exit 1
kubectl --request-timeout=30s -n "$ns" delete job "$job" --cascade=background --wait=true
# Wait only for the real controller/GC fixture. The Go reader independently
# revalidates all three complete API sources with its restricted identity.
objects_gone() {
  workloads | jq -e --arg wl "$workload_uid" 'all(.items[]; .metadata.uid != $wl)' >/dev/null &&
    kubectl --request-timeout=10s -n "$ns" get pods -o json |
      jq -e --arg pod "$pod_uid" 'all(.items[]; .metadata.uid != $pod)' >/dev/null &&
    kubectl --request-timeout=10s -n "$ns" get resourceclaims -o json |
      jq -e --arg claim "$claim_uid" 'all(.items[]; .metadata.uid != $claim)' >/dev/null &&
    kubectl --request-timeout=10s get --raw "/apis/kueue.x-k8s.io/v1beta2/clusterqueues/$queue" |
      jq -e '.status.reservingWorkloads == 0 and .status.admittedWorkloads == 0' >/dev/null
}
wait_for "simulated DRA Pod/Claim/Workload teardown and idle queue" objects_gone
dra_candidate released
echo "PASS: actual v1beta2 DRA composite API snapshot; no physical GPU or Allocation release authority"

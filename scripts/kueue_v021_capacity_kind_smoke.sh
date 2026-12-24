#!/usr/bin/env bash
# Real Kueue capacity accounting over a synthetic ResourceSlice, no driver.
set -Eeuo pipefail
[[ "${CCP_DISPOSABLE_KIND_SMOKE:-}" == 1 && $# == 2 ]] || {
  echo "explicit disposable capacity fixture required" >&2; exit 2;
}
name="$1"
dir="$2"
[[ "$name" =~ ^ccp-kueue-v21-[0-9]+-[0-9]+$ &&
   "${KUBECONFIG:-}" == "$dir/kubeconfig" && -f "$KUBECONFIG" &&
   -x "$dir/queue-candidate.test" &&
   "$(kubectl config current-context)" == "kind-$name" ]] || {
  echo "refusing non-disposable v0.21 context" >&2; exit 2;
}
ns=ccp-kueue-v21-capacity
queue=ccp-v21-capacity
resource=ccp.example.com/memory
driver=ccp-capacity.example.com
selector=ccp-capacity-test/unplaced
fail() {
  local rc=$?
  echo "v0.21 capacity-only fixture failed: $rc" >&2
  kubectl --request-timeout=10s -n "$ns" get jobs,pods,workloads,resourceclaims -o wide >&2 || true
  kubectl --request-timeout=10s get clusterqueue "$queue" -o yaml >&2 || true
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
  echo "timed out: $description" >&2; return 1
}
# A synthetic publication is not a kubelet plugin. Force all Job Pods to
# remain unplaced, independent of the synthetic device's availability.
kubectl --request-timeout=10s get nodes -l "$selector=true" -o json |
  jq -e '(.items | type == "array" and length == 0)' >/dev/null
kubectl apply -f - <<YAML
apiVersion: v1
kind: Namespace
metadata: {name: $ns}
---
apiVersion: resource.k8s.io/v1
kind: DeviceClass
metadata: {name: $driver}
spec:
  selectors:
  - cel:
      expression: "device.driver == '$driver'"
---
apiVersion: resource.k8s.io/v1
kind: ResourceSlice
metadata: {name: ccp-v21-capacity-only}
spec:
  driver: $driver
  pool: {name: ccp-capacity-only, generation: 1, resourceSliceCount: 1}
  allNodes: true
  devices:
  - name: synthetic-gpu
    allowMultipleAllocations: true
    capacity:
      $driver/memory:
        value: 64Gi
---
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
  - coveredResources: [cpu, memory, $resource]
    flavors:
    - name: $queue
      resources:
      - {name: cpu, nominalQuota: '2'}
      - {name: memory, nominalQuota: '2Gi'}
      - {name: $resource, nominalQuota: 64Gi}
---
apiVersion: kueue.x-k8s.io/v1beta2
kind: LocalQueue
metadata: {name: $queue, namespace: $ns}
spec: {clusterQueue: $queue}
YAML
# Fail if the server prunes consumable-capacity fields.
kubectl --request-timeout=10s get resourceslice ccp-v21-capacity-only -o json |
  jq -e --arg r "$driver/memory" --arg driver "$driver" '
    .spec.driver == $driver and .spec.allNodes == true and
    (.spec.devices | length == 1) and .spec.devices[0].allowMultipleAllocations == true and
    .spec.devices[0].capacity[$r].value == "64Gi"' >/dev/null
submit_job() {
  local job="$1" amount="$2"
  kubectl apply -f - <<YAML
apiVersion: resource.k8s.io/v1
kind: ResourceClaimTemplate
metadata: {name: $job, namespace: $ns}
spec:
  spec:
    devices:
      requests:
      - name: gpu
        exactly:
          deviceClassName: $driver
          count: 1
          capacity:
            requests:
              $driver/memory: $amount
---
apiVersion: batch/v1
kind: Job
metadata:
  name: $job
  namespace: $ns
  annotations:
    compute-control-panel.io/tenant-id: tenant-capacity
    compute-control-panel.io/workload-id: $job
    compute-control-panel.io/desired-generation: '7'
  labels:
    kueue.x-k8s.io/queue-name: $queue
spec:
  parallelism: 1
  completions: 1
  backoffLimit: 0
  template:
    spec:
      restartPolicy: Never
      nodeSelector: {$selector: 'true'}
      containers:
      - name: consumer
        image: registry.k8s.io/pause:3.10
        resources:
          requests: {cpu: 100m, memory: 32Mi}
          claims: [{name: gpu}]
      resourceClaims:
      - name: gpu
        resourceClaimTemplateName: $job
YAML
  kubectl --request-timeout=10s -n "$ns" get resourceclaimtemplate "$job" -o json |
    jq -e --arg r "$driver/memory" --arg q "$amount" '
      .spec.spec.devices.requests[0].exactly.capacity.requests[$r] == $q' >/dev/null
}
workloads() {
  kubectl --request-timeout=10s get --raw "/apis/kueue.x-k8s.io/v1beta2/namespaces/$ns/workloads"
}
workload_for() {
  workloads | jq -ce --arg uid "$1" '
    select(.kind == "WorkloadList" and .apiVersion == "kueue.x-k8s.io/v1beta2" and
           (.metadata.resourceVersion | type == "string" and length > 0) and
           (.metadata.continue // "") == "" and (.items | type == "array")) |
    [.items[] | select(any(.metadata.ownerReferences[]?; .kind == "Job" and .uid == $uid))] |
    if length == 1 then .[0] else empty end'
}
# For this whole-GiB fixture compare exact binary or decimal byte spellings.
admitted() {
  local uid="$1" gib="$2"
  workload_for "$uid" | jq -e --arg r "$resource" --arg q "$queue" \
    --arg gi "${gib}Gi" --arg bytes "$((gib * 1073741824))" '
      .status.admission.clusterQueue == $q and
      any(.status.conditions[]?; .type == "QuotaReserved" and .status == "True") and
      any(.status.conditions[]?; .type == "Admitted" and .status == "True") and
      (.status.admission.podSetAssignments | length == 1) and
      (.status.admission.podSetAssignments[0].resourceUsage[$r] | tostring | . == $gi or . == $bytes)' >/dev/null
}
pending() {
  workload_for "$1" | jq -e --arg r "$resource" '
    .status.admission == null and
    any(.status.conditions[]?; .type == "QuotaReserved" and .status == "False" and
        ((.message // "") | contains($r)))' >/dev/null
}
queue_at() {
  local gib="$1" count="$2"
  kubectl --request-timeout=10s get --raw "/apis/kueue.x-k8s.io/v1beta2/clusterqueues/$queue" |
    jq -e --arg uid "$cq_uid" --arg r "$resource" --arg q "$queue" \
      --arg gi "${gib}Gi" --arg bytes "$((gib * 1073741824))" --argjson count "$count" '
      .metadata.uid == $uid and .status.reservingWorkloads == $count and .status.admittedWorkloads == $count and
      ([.status.flavorsReservation[] | select(.name == $q) | .resources[] | select(.name == $r)] |
        length == 1 and (.[0].total | tostring | . == $gi or . == $bytes))' >/dev/null
}
unplaced() {
  kubectl --request-timeout=10s -n "$ns" get pods -o json |
    jq -e '(.items | type == "array") and all(.items[]; (.spec.nodeName // "") == "")' >/dev/null &&
  kubectl --request-timeout=10s -n "$ns" get resourceclaims -o json |
    jq -e '(.items | type == "array") and all(.items[]; .status.allocation == null)' >/dev/null
}
submit_job cap-a 24Gi
a="$(kubectl -n "$ns" get job cap-a -o jsonpath='{.metadata.uid}')"
wait_for "24Gi reservation" admitted "$a" 24
submit_job cap-b 16Gi
b="$(kubectl -n "$ns" get job cap-b -o jsonpath='{.metadata.uid}')"
wait_for "16Gi reservation" admitted "$b" 16
submit_job cap-c 32Gi
c="$(kubectl -n "$ns" get job cap-c -o jsonpath='{.metadata.uid}')"
wait_for "32Gi rejected by capacity quota" pending "$c"
cq_uid="$(kubectl get clusterqueue "$queue" -o jsonpath='{.metadata.uid}')"
lq_uid="$(kubectl -n "$ns" get localqueue "$queue" -o jsonpath='{.metadata.uid}')"
wl_a="$(workload_for "$a")"; wl_b="$(workload_for "$b")"; wl_c="$(workload_for "$c")"
wa="$(jq -er .metadata.uid <<< "$wl_a")"; wb="$(jq -er .metadata.uid <<< "$wl_b")"; wc="$(jq -er .metadata.uid <<< "$wl_c")"
na="$(jq -er .metadata.name <<< "$wl_a")"; nb="$(jq -er .metadata.name <<< "$wl_b")"; nc="$(jq -er .metadata.name <<< "$wl_c")"
same_workload() {
  workload_for "$1" | jq -e --arg uid "$2" '.metadata.uid == $uid' >/dev/null
}
before() {
  admitted "$a" 24 && admitted "$b" 16 && pending "$c" && queue_at 40 2 &&
    same_workload "$a" "$wa" && same_workload "$b" "$wb" && same_workload "$c" "$wc" && unplaced
}
wait_for "40Gi reserved / 32Gi waiting / no placed or allocated Pod" before
# Only read access for the CCP observer, constrained to exact test names.
kubectl apply -f - <<YAML
apiVersion: v1
kind: ServiceAccount
metadata: {name: capacity-reader, namespace: $ns}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: capacity-reader, namespace: $ns}
rules:
- {apiGroups: [batch], resources: [jobs], resourceNames: [cap-a, cap-b, cap-c], verbs: [get]}
- {apiGroups: [''], resources: [pods], verbs: [list]}
- {apiGroups: [kueue.x-k8s.io], resources: [workloads], verbs: [list]}
- {apiGroups: [kueue.x-k8s.io], resources: [workloads], resourceNames: [$na, $nb, $nc], verbs: [get]}
- {apiGroups: [kueue.x-k8s.io], resources: [localqueues], resourceNames: [$queue], verbs: [get]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: capacity-reader, namespace: $ns}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: capacity-reader}
subjects:
- {kind: ServiceAccount, name: capacity-reader, namespace: $ns}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: ccp-v21-capacity-reader}
rules:
- {apiGroups: [kueue.x-k8s.io], resources: [clusterqueues], resourceNames: [$queue], verbs: [get]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: ccp-v21-capacity-reader}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: ccp-v21-capacity-reader}
subjects:
- {kind: ServiceAccount, name: capacity-reader, namespace: $ns}
YAML
sa="system:serviceaccount:$ns:capacity-reader"
[[ "$(kubectl auth can-i list workloads.kueue.x-k8s.io --as="$sa" -n default || true)" == no ]] || exit 1
[[ "$(kubectl auth can-i get clusterqueues.kueue.x-k8s.io/ccp-v21 --as="$sa" || true)" == no ]] || exit 1
for resource_kind in jobs.batch pods workloads.kueue.x-k8s.io localqueues.kueue.x-k8s.io; do
  for verb in create update patch delete; do
    [[ "$(kubectl auth can-i "$verb" "$resource_kind" --as="$sa" -n "$ns" || true)" == no ]] || exit 1
  done
done
for verb in create update patch delete; do
  [[ "$(kubectl auth can-i "$verb" clusterqueues.kueue.x-k8s.io/"$queue" --as="$sa" || true)" == no ]] || exit 1
done
(umask 077; kubectl -n "$ns" create token capacity-reader --duration=20m > "$dir/capacity.token")
export CCP_KUEUE_V21_CAP_TOKEN="$dir/capacity.token" CCP_KUEUE_V21_CAP_LQ_UID="$lq_uid" CCP_KUEUE_V21_CAP_CQ_UID="$cq_uid"
export CCP_KUEUE_V21_CAP_A="$a" CCP_KUEUE_V21_CAP_B="$b" CCP_KUEUE_V21_CAP_C="$c"
export CCP_KUEUE_V21_CAP_WA="$wa" CCP_KUEUE_V21_CAP_WB="$wb" CCP_KUEUE_V21_CAP_WC="$wc"
export CCP_KUEUE_V21_CAP_PRIOR="$dir/capacity-prior.json"
capacity_candidate() {
  CCP_KUEUE_V21_CAP_PHASE="$1" "$dir/queue-candidate.test" \
    -test.run '^TestKueueV1Beta2CapacityQuotaKind$' -test.v -test.timeout=90s
}
capacity_candidate before
manager_selector="$(kubectl --request-timeout=10s -n kueue-system get deployment kueue-controller-manager -o json |
  jq -er '.spec.selector.matchLabels | to_entries | map(.key + "=" + .value) | join(",")')"
[[ -n "$manager_selector" ]] || exit 1
manager_pods() {
  kubectl --request-timeout=10s -n kueue-system get pods -l "$manager_selector" -o json
}
controller_uid="$(manager_pods |
  jq -er 'if (.items | length) == 1 then .items[0].metadata.uid else empty end')"
kubectl -n kueue-system rollout restart deployment/kueue-controller-manager
kubectl -n kueue-system rollout status deployment/kueue-controller-manager --timeout=240s
controller_replaced() {
  manager_pods | jq -e --arg uid "$controller_uid" '
    (.items | length == 1) and .items[0].metadata.uid != $uid and
    any(.items[0].status.conditions[]?; .type == "Ready" and .status == "True")' >/dev/null
}
wait_for "capacity controller replacement" controller_replaced
wait_for "same UID reservations total 40Gi after restart" before
capacity_candidate recovered
[[ "$(kubectl -n "$ns" get job cap-a -o jsonpath='{.metadata.uid}')" == "$a" ]] || exit 1
kubectl --request-timeout=30s -n "$ns" delete job cap-a --cascade=background --wait=true
after() {
  admitted "$b" 16 && admitted "$c" 32 && queue_at 48 2 &&
    same_workload "$b" "$wb" && same_workload "$c" "$wc" && unplaced &&
    workloads | jq -e --arg uid "$wa" --arg job "$a" '(.items | type == "array") and all(.items[];
      .metadata.uid != $uid and (any(.metadata.ownerReferences[]?; .uid == $job) | not))' >/dev/null
}
wait_for "32Gi admitted with original UID / 48Gi total after fixture deletion" after
capacity_candidate readmitted
echo "PASS: logical 64Gi quota: 40Gi reserved, 32Gi denied, 40Gi after restart, 48Gi after fixture deletion; no physical allocation or CCP budget release"

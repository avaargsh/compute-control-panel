#!/usr/bin/env bash
# Fresh-install v0.21.0 observation acceptance only; not an upgrade or release proof.
set -Eeuo pipefail
[[ "${CCP_DISPOSABLE_KIND_SMOKE:-}" == 1 ]] || { echo "explicit disposable opt-in required" >&2; exit 2; }
for tool in kind kubectl jq go docker curl git python3 sha256sum base64; do
  command -v "$tool" >/dev/null || { echo "missing $tool" >&2; exit 2; }
done

source_sha="$(git rev-parse --verify HEAD)"
[[ "$source_sha" =~ ^[0-9a-f]{40}$ ]] || exit 2
dir="$(mktemp -d)"
export KUBECONFIG="$dir/kubeconfig"
name="ccp-kueue-v21-${RANDOM}-${RANDOM}"
ns=ccp-kueue-v21
job=ccp-job
image="kindest/node:v1.36.4@sha256:099e049362a1526b2db71494e1947aae99bd16290d7c895f2b7ea312e3cbfaed"
manifest_sha="1d0ee916d30e5818db1bc14a74ac98906db68c049b9732ed44e9147784ca2224"
observer_image="ccp-kueue-observe:$name"
created=false
built=false
cleanup() {
  local status=$?
  if [[ "$created" == true ]]; then
    if [[ "$status" != 0 && "$(kubectl config current-context 2>/dev/null)" == "kind-$name" ]]; then
      kubectl --request-timeout=10s -n "$ns" get job,pod,workload -o wide >&2 || true
      kubectl --request-timeout=10s -n kueue-system logs deploy/kueue-controller-manager --tail=60 >&2 || true
    fi
    kind delete cluster --name "$name" --kubeconfig "$KUBECONFIG" || status=1
  fi
  if [[ "$built" == true ]]; then docker image rm "$observer_image" >/dev/null || true; fi
  rm -rf "$dir"
  exit "$status"
}
trap cleanup EXIT

# Never reuse an existing cluster or the user's kubeconfig.
existing_clusters="$(kind get clusters)" || exit 2
if grep -Fxq "$name" <<< "$existing_clusters"; then echo "disposable name collision" >&2; exit 2; fi
created=true
kind create cluster --name "$name" --image "$image" --kubeconfig "$KUBECONFIG" --wait 180s
[[ "$(kubectl config current-context)" == "kind-$name" ]] || exit 2
kubectl --request-timeout=20s version -o json | jq -e '.serverVersion.gitVersion == "v1.36.4"' >/dev/null
printf 'source_sha=%s kind_version=%s node_image=%s\n' "$source_sha" "$(kind version)" "$image"

curl -fLSs --retry 3 --retry-delay 2 --max-time 120 -o "$dir/kueue.yaml" \
  https://github.com/kubernetes-sigs/kueue/releases/download/v0.21.0/manifests.yaml
printf '%s  %s\n' "$manifest_sha" "$dir/kueue.yaml" | sha256sum --check --status
printf 'kueue_release=v0.21.0 manifest_sha256=%s\n' "$manifest_sha"
kubectl --request-timeout=120s apply --server-side -f "$dir/kueue.yaml"
kubectl -n kueue-system wait deployment/kueue-controller-manager --for=condition=Available --timeout=300s

# A fresh v0.21 installation should have migrated storage metadata but no legacy
# served endpoint. This does not prove historical objects have been migrated.
kubectl --request-timeout=30s get crds -o json > "$dir/crds.json"
python3 -B .github/scripts/kueue_crd_preflight.py --check storage-metadata \
  < "$dir/crds.json" > "$dir/preflight.json"
jq -e '.checks.storage_metadata.status == "CLEAR" and
       .checks.current_reader_crd_served.status == "HOLD" and
       .checks.target_ccp_api.status == "HOLD" and .upgrade_approved == false' "$dir/preflight.json" >/dev/null
kubectl --request-timeout=20s get --raw /apis/kueue.x-k8s.io | jq -e '
  any(.versions[]; .version == "v1beta2") and
  (any(.versions[]; .version == "v1beta1") | not)' >/dev/null
echo "PASS: v0.21.0 fresh storage and removed legacy API discovery; upgrade HOLD"

kubectl create namespace "$ns"
cat > "$dir/queues.yaml" <<YAML
apiVersion: kueue.x-k8s.io/v1beta2
kind: ResourceFlavor
metadata: {name: ccp-v21}
---
apiVersion: kueue.x-k8s.io/v1beta2
kind: ClusterQueue
metadata: {name: ccp-v21}
spec:
  namespaceSelector: {}
  resourceGroups:
  - coveredResources: [cpu, memory]
    flavors:
    - name: ccp-v21
      resources:
      - {name: cpu, nominalQuota: '2'}
      - {name: memory, nominalQuota: '2Gi'}
---
apiVersion: kueue.x-k8s.io/v1beta2
kind: LocalQueue
metadata: {name: ccp-v21, namespace: $ns}
spec: {clusterQueue: ccp-v21}
YAML
queue_ready=false
for attempt in $(seq 1 30); do
  if kubectl --request-timeout=20s apply -f "$dir/queues.yaml" >"$dir/queues.out" 2>"$dir/queues.err"; then
    queue_ready=true
    break
  fi
  cat "$dir/queues.err" >&2
  grep -Eq 'failed calling webhook|conversion webhook|connect: connection refused|no endpoints available' "$dir/queues.err" || exit 1
  sleep 2
done
[[ "$queue_ready" == true ]] || exit 1

kubectl apply -f - <<YAML
apiVersion: v1
kind: ServiceAccount
metadata: {name: observer, namespace: $ns}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: observer, namespace: $ns}
rules:
- apiGroups: [batch]
  resources: [jobs]
  verbs: [get]
- apiGroups: ['']
  resources: [pods]
  verbs: [list]
- apiGroups: [kueue.x-k8s.io]
  resources: [workloads]
  verbs: [list]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: observer, namespace: $ns}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: observer}
subjects:
- {kind: ServiceAccount, name: observer, namespace: $ns}
YAML
sa="system:serviceaccount:$ns:observer"
for permission in 'get jobs.batch' 'list pods' 'list workloads.kueue.x-k8s.io'; do
  read -r verb resource <<< "$permission"
  [[ "$(kubectl auth can-i "$verb" "$resource" --as="$sa" -n "$ns")" == yes ]] || exit 1
done
for resource in jobs.batch workloads.kueue.x-k8s.io; do
  for verb in create update patch delete; do
    [[ "$(kubectl auth can-i "$verb" "$resource" --as="$sa" -n "$ns" || true)" == no ]] || exit 1
  done
done
[[ "$(kubectl auth can-i list workloads.kueue.x-k8s.io --as="$sa" -n default || true)" == no ]] || exit 1

CGO_ENABLED=0 go build -trimpath -o "$dir/kueue-observe" ./cmd/kueue-observe
mkdir "$dir/build"
cp "$dir/kueue-observe" "$dir/build/"
cat > "$dir/build/Dockerfile" <<'DOCKER'
FROM scratch
COPY kueue-observe /kueue-observe
USER 65532:65532
ENTRYPOINT ["/kueue-observe"]
DOCKER
docker build --quiet -t "$observer_image" "$dir/build"
built=true
kind load docker-image "$observer_image" --name "$name"

create_job() {
  kubectl apply -f - <<YAML
apiVersion: batch/v1
kind: Job
metadata:
  name: $job
  namespace: $ns
  annotations:
    compute-control-panel.io/tenant-id: tenant-a
    compute-control-panel.io/workload-id: workload-a
    compute-control-panel.io/desired-generation: '7'
  labels:
    kueue.x-k8s.io/queue-name: ccp-v21
spec:
  parallelism: 1
  completions: 1
  template:
    spec:
      restartPolicy: Never
      nodeSelector: {ccp-kueue-v21/eligible: 'true'}
      containers:
      - name: hold
        image: busybox:1.36
        command: [sh, -c, 'sleep 600']
        resources:
          requests: {cpu: 100m, memory: 32Mi}
YAML
}
wait_for() {
  local description="$1"; shift
  for _ in $(seq 1 90); do
    if "$@"; then return 0; fi
    sleep 2
  done
  echo "timed out: $description" >&2
  return 1
}
workloads() {
  kubectl --request-timeout=10s get --raw "/apis/kueue.x-k8s.io/v1beta2/namespaces/$ns/workloads"
}
admitted() {
  workloads | jq -e --arg uid "$uid" '
    [.items[] | select(any(.metadata.ownerReferences[]?; .kind == "Job" and .uid == $uid))
     | select(.status.admission.clusterQueue == "ccp-v21" and
              any(.status.conditions[]?; .type == "Admitted" and .status == "True") and
              any(.status.conditions[]?; .type == "QuotaReserved" and .status == "True"))] | length == 1' >/dev/null
}
placed() {
  kubectl --request-timeout=10s -n "$ns" get pods -l "batch.kubernetes.io/controller-uid=$uid" -o json |
    jq -e --arg node "$node" '[.items[] | select(.spec.nodeName == $node and
      any(.status.conditions[]?; .type == "PodScheduled" and .status == "True"))] | length == 1' >/dev/null
}
phase_is() {
  [[ "$(kubectl --request-timeout=10s -n "$ns" get pod "observe-$1" -o jsonpath='{.status.phase}')" == "$2" ]]
}
observe() {
  local tag="$1" pin="$2" version="$3" expected_phase="$4"
  kubectl apply -f - <<YAML
apiVersion: v1
kind: Pod
metadata: {name: observe-$tag, namespace: $ns}
spec:
  serviceAccountName: observer
  restartPolicy: Never
  containers:
  - name: observer
    image: $observer_image
    imagePullPolicy: Never
    args: ['--tenant', tenant-a, '--workload', workload-a, '--generation', '7', '--namespace', '$ns', '--job', '$job', '--uid', '$pin', '--kueue-api-version', '$version']
    securityContext:
      allowPrivilegeEscalation: false
      capabilities: {drop: [ALL]}
      runAsNonRoot: true
      readOnlyRootFilesystem: true
YAML
  wait_for "observer $tag $expected_phase" phase_is "$tag" "$expected_phase"
  kubectl --request-timeout=20s -n "$ns" logs "observe-$tag" > "$dir/$tag.log"
}
check_observation() {
  local tag="$1" expected="$2"
  jq -e --arg stage "$expected" --arg job "$uid" --arg workload "$workload_uid" --arg ns "$ns" '
    .Stage == $stage and .Evidence.Job.UID == $job and
    .Evidence.Job.Namespace == $ns and .Evidence.KueueWorkload.UID == $workload and
    .Evidence.KueueQuotaReserved == true and .Evidence.KueueAdmitted == true and
    .Evidence.KueueClusterQueue == "ccp-v21" and
    (.Evidence.KueuePodSetAssignmentsJSON | fromjson | type == "array" and length > 0) and
    .Provenance.Source == "kubernetes-https-readonly-unattested" and
    .Provenance.AdapterVersion == "kueue-v1beta2-single-pod-v1"' "$dir/$tag.log" >/dev/null
}

create_job
uid="$(kubectl -n "$ns" get job "$job" -o jsonpath='{.metadata.uid}')"
[[ -n "$uid" ]] || exit 1
wait_for "admitted v1beta2 workload" admitted
workload_uid="$(workloads | jq -er --arg uid "$uid" '
  [.items[] | select(any(.metadata.ownerReferences[]?; .uid == $uid and .kind == "Job"))]
  | if length == 1 then .[0].metadata.uid else empty end')"
[[ -n "$workload_uid" ]] || exit 1
observe legacy "$uid" v1beta1 Failed
grep -Fq 'Kubernetes API object returned HTTP 404' "$dir/legacy.log"
echo "PASS: removed legacy endpoint fails without fallback"
observe admitted "$uid" v1beta2 Succeeded
check_observation admitted KUEUE_ADMITTED
echo "PASS: v0.21.0 pinned v1beta2 admission observation"

node="$(kubectl get nodes -o json | jq -er 'if (.items | length) == 1 then .items[0].metadata.name else empty end')"
kubectl label node "$node" ccp-kueue-v21/eligible=true --overwrite
wait_for "placed CPU pod" placed
observe placed "$uid" v1beta2 Succeeded
check_observation placed POD_PLACED
jq -e --arg node "$node" '.Evidence.PodNodeName == $node and
  (.Evidence.Pod.UID | type == "string" and length > 0)' "$dir/placed.log" >/dev/null
echo "PASS: v0.21.0 pinned v1beta2 placement observation"

workload_name="$(workloads | jq -er --arg uid "$workload_uid" '
  [.items[] | select(.metadata.uid == $uid)] |
  if length == 1 then .[0].metadata.name else empty end')"
[[ -n "$workload_name" ]] || exit 1

# Separate, narrowly scoped ServiceAccount: do not broaden the original
# namespace-only Job observer. The host-side Go test gets only a token + CA.
kubectl apply -f - <<YAML
apiVersion: v1
kind: ServiceAccount
metadata: {name: queue-candidate, namespace: $ns}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: queue-candidate, namespace: $ns}
rules:
- apiGroups: [batch]
  resources: [jobs]
  verbs: [get]
  resourceNames: [$job]
- apiGroups: ['']
  resources: [pods]
  verbs: [list]
- apiGroups: [kueue.x-k8s.io]
  resources: [workloads]
  verbs: [list]
- apiGroups: [kueue.x-k8s.io]
  resources: [workloads]
  verbs: [get]
  resourceNames: [$workload_name]
- apiGroups: [kueue.x-k8s.io]
  resources: [localqueues]
  verbs: [get]
  resourceNames: [ccp-v21]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: queue-candidate, namespace: $ns}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: queue-candidate}
subjects:
- {kind: ServiceAccount, name: queue-candidate, namespace: $ns}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: queue-candidate}
rules:
- apiGroups: [kueue.x-k8s.io]
  resources: [clusterqueues]
  verbs: [get]
  resourceNames: [ccp-v21]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: queue-candidate}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: queue-candidate}
subjects:
- {kind: ServiceAccount, name: queue-candidate, namespace: $ns}
YAML
candidate_sa="system:serviceaccount:$ns:queue-candidate"
[[ "$(kubectl auth can-i get clusterqueues.kueue.x-k8s.io/ccp-v21 --as="$candidate_sa")" == yes ]] || exit 1
[[ "$(kubectl auth can-i get clusterqueues.kueue.x-k8s.io/other --as="$candidate_sa" || true)" == no ]] || exit 1
[[ "$(kubectl auth can-i list clusterqueues.kueue.x-k8s.io --as="$candidate_sa" || true)" == no ]] || exit 1
[[ "$(kubectl auth can-i list workloads.kueue.x-k8s.io --as="$candidate_sa" -n default || true)" == no ]] || exit 1
[[ "$(kubectl auth can-i get workloads.kueue.x-k8s.io/"$workload_name" --as="$candidate_sa" -n "$ns")" == yes ]] || exit 1
[[ "$(kubectl auth can-i get localqueues.kueue.x-k8s.io/ccp-v21 --as="$candidate_sa" -n "$ns")" == yes ]] || exit 1
[[ "$(kubectl auth can-i get localqueues.kueue.x-k8s.io/other --as="$candidate_sa" -n "$ns" || true)" == no ]] || exit 1
for resource in jobs.batch workloads.kueue.x-k8s.io localqueues.kueue.x-k8s.io; do
  for verb in create update patch delete; do
    [[ "$(kubectl auth can-i "$verb" "$resource" --as="$candidate_sa" -n "$ns" || true)" == no ]] || exit 1
  done
done
for verb in create update patch delete; do
  [[ "$(kubectl auth can-i "$verb" clusterqueues.kueue.x-k8s.io/ccp-v21 --as="$candidate_sa" || true)" == no ]] || exit 1
done
go test -c -o "$dir/queue-candidate.test" ./internal/provider
(
  umask 077
  kubectl --request-timeout=20s -n "$ns" create token queue-candidate --duration=20m > "$dir/candidate.token"
  kubectl config view --raw --minify --flatten -o json |
    jq -er '.clusters[0].cluster."certificate-authority-data"' | base64 -d > "$dir/candidate.ca"
)
CCP_KUEUE_V21_API="$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')"
export CCP_KUEUE_V21_API
export CCP_KUEUE_V21_CA="$dir/candidate.ca" CCP_KUEUE_V21_TOKEN="$dir/candidate.token"
export CCP_KUEUE_V21_JOB_UID="$uid" CCP_KUEUE_V21_WL_UID="$workload_uid"
CCP_KUEUE_V21_LQ_UID="$(kubectl -n "$ns" get localqueue ccp-v21 -o jsonpath='{.metadata.uid}')"
CCP_KUEUE_V21_CQ_UID="$(kubectl get clusterqueue ccp-v21 -o jsonpath='{.metadata.uid}')"
export CCP_KUEUE_V21_LQ_UID CCP_KUEUE_V21_CQ_UID
export CCP_KUEUE_V21_PRIOR="$dir/candidate-prior.json"
queue_candidate() {
  CCP_KUEUE_V21_CANDIDATE_PHASE="$1" "$dir/queue-candidate.test" \
    -test.run '^TestKueueV1Beta2QueueCandidateKind$' -test.v -test.timeout=75s
}
queue_candidate binding

# Real controller-process replacement while the existing CPU reservation is
# live. No object recreation or API-version fallback is permitted here.
manager_selector="$(kubectl --request-timeout=10s -n kueue-system get deployment kueue-controller-manager -o json |
  jq -er '.spec.selector.matchLabels | to_entries | map(.key + "=" + .value) | join(",")')"
[[ -n "$manager_selector" ]] || exit 1
manager_pods() {
  kubectl --request-timeout=10s -n kueue-system get pods -l "$manager_selector" -o json
}
controller_before="$(manager_pods | jq -er 'if (.items | length) == 1 then .items[0].metadata.uid else empty end')"
[[ -n "$controller_before" ]] || exit 1
kubectl --request-timeout=30s -n kueue-system rollout restart deployment/kueue-controller-manager
kubectl -n kueue-system rollout status deployment/kueue-controller-manager --timeout=240s
controller_replaced() {
  manager_pods | jq -e --arg old "$controller_before" '
    (.items | length) == 1 and .items[0].metadata.uid != $old and
    any(.items[0].status.conditions[]?; .type == "Ready" and .status == "True")' >/dev/null
}
wait_for "replacement Kueue controller Pod" controller_replaced
wait_for "existing v1beta2 admission after controller restart" admitted
wait_for "existing placement after controller restart" placed
queue_reserved_once() {
  kubectl --request-timeout=10s get --raw /apis/kueue.x-k8s.io/v1beta2/clusterqueues/ccp-v21 |
    jq -e '.status.reservingWorkloads == 1 and .status.admittedWorkloads == 1' >/dev/null
}
wait_for "single live reservation after controller restart" queue_reserved_once
queue_candidate recovered
echo "PASS: controller Pod replaced; exact CPU reservation still counted once"

# Independent admin observation only, not CCP release authority.
kubectl --request-timeout=30s -n "$ns" delete job "$job" --cascade=background --wait=true
released() {
  workloads | jq -e --arg job "$uid" --arg wl "$workload_uid" '
    .kind == "WorkloadList" and .apiVersion == "kueue.x-k8s.io/v1beta2" and
    (.metadata.resourceVersion | type == "string" and length > 0) and
    (.metadata.continue // "") == "" and (.items | type == "array") and
    all(.items[]; .metadata.uid != $wl and
        (any(.metadata.ownerReferences[]?; .uid == $job and .kind == "Job") | not))' >/dev/null &&
  kubectl --request-timeout=10s -n "$ns" get pods -l "batch.kubernetes.io/controller-uid=$uid" -o json |
    jq -e '.items | length == 0' >/dev/null &&
  kubectl --request-timeout=10s get --raw /apis/kueue.x-k8s.io/v1beta2/clusterqueues/ccp-v21 |
    jq -e '.status.reservingWorkloads == 0 and .status.admittedWorkloads == 0' >/dev/null
}
wait_for "controller Workload/Pod absence and idle queue" released
echo "PASS: controller quota and object disappearance observed independently"
queue_candidate clear
create_job
new_uid="$(kubectl -n "$ns" get job "$job" -o jsonpath='{.metadata.uid}')"
[[ -n "$new_uid" && "$new_uid" != "$uid" ]] || exit 1
observe stale "$uid" v1beta2 Failed
grep -Fq 'kueue-observe: read-only observation failed:' "$dir/stale.log"
echo "PASS: stale Job UID rejected after recreation"
queue_candidate stale
# The independent DRA fixture uses the same private cluster, not the CPU
# observer's ServiceAccount or predecessor snapshot.
bash scripts/kueue_v021_dra_release_kind_smoke.sh "$name" "$dir"
bash scripts/kueue_v021_capacity_kind_smoke.sh "$name" "$dir"
echo "HOLD: no storage migration, CCP release authority, or physical DRA/GPU proof"

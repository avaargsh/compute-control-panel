#!/usr/bin/env bash
# Disposable relist/restart acceptance. Kubernetes resourceVersion is compared
# only for equality. This is not Allocation RELEASED or a GPU readiness claim.
set -Eeuo pipefail
if [[ "${CCP_DISPOSABLE_KIND_SMOKE:-}" != "1" ]]; then
  echo "Explicit CCP_DISPOSABLE_KIND_SMOKE=1 required" >&2
  exit 2
fi
for tool in kubectl jq docker; do
  command -v "$tool" >/dev/null || { echo "missing $tool" >&2; exit 2; }
done
dir="${CCP_RELIST_DIR:?}"
ns="${CCP_RELIST_NS:?}"
pg_port="${CCP_RELIST_PG_PORT:?}"
pg_name="${CCP_RELIST_PG_NAME:?}"
api_host="${CCP_RELIST_API_HOST:?}"
api_port="${CCP_RELIST_API_PORT:?}"
binding_role_dsn="postgres://ccp_kueue_job_binding:kueue-binding-ci-only@127.0.0.1:${pg_port}/postgres?sslmode=disable"
journal_dsn="postgres://postgres:compute-ci@127.0.0.1:${pg_port}/postgres?sslmode=disable"
worker_dsn="postgres://ccp_delete_worker_smoke:delete-worker-ci-only@127.0.0.1:${pg_port}/postgres?sslmode=disable"
[[ "$binding_role_dsn" != "$journal_dsn" ]] || { echo "relist journal login must not be the binding login" >&2; exit 1; }
smoke="$dir/kueue-provider-smoke"
[[ -x "$smoke" ]] || { echo "missing kueue-provider-smoke" >&2; exit 1; }

run_relist() {
  local outfile="$1"
  shift
  local acceptance_dsn="$journal_dsn" delete_dsn=""
  if [[ "${2:-}" == delete || "${2:-}" == recover-delete ]]; then
    acceptance_dsn=""
    delete_dsn="$worker_dsn"
  fi
  set +e
  CCP_DISPOSABLE_KIND_SMOKE=1 \
    POD_NAMESPACE="$ns" \
    KUBERNETES_SERVICE_HOST="$api_host" \
    KUBERNETES_SERVICE_PORT_HTTPS="$api_port" \
    CCP_KUEUE_SA_CA="$dir/kube-ca.crt" \
    CCP_KUEUE_SA_TOKEN="$dir/sa.token" \
    CCP_KUEUE_BINDING_DSN="$binding_role_dsn" \
    CCP_KUEUE_JOURNAL_DSN="$acceptance_dsn" \
    CCP_KUEUE_DELETE_WORKER_DSN="$delete_dsn" \
    CCP_KUEUE_RELIST_PRIOR="${CCP_KUEUE_RELIST_PRIOR:-}" \
    CCP_KUEUE_RELIST_RESTART="${CCP_KUEUE_RELIST_RESTART:-}" \
    "$smoke" "$@" >"$outfile" 2>"$outfile.err"
  local code=$?
  set -e
  return "$code"
}

sigkill_relist() {
  local outfile="$1"
  shift
  local acceptance_dsn="$journal_dsn" delete_dsn=""
  if [[ "${2:-}" == delete || "${2:-}" == recover-delete ]]; then
    acceptance_dsn=""
    delete_dsn="$worker_dsn"
  fi
  CCP_DISPOSABLE_KIND_SMOKE=1 \
    POD_NAMESPACE="$ns" \
    KUBERNETES_SERVICE_HOST="$api_host" \
    KUBERNETES_SERVICE_PORT_HTTPS="$api_port" \
    CCP_KUEUE_SA_CA="$dir/kube-ca.crt" \
    CCP_KUEUE_SA_TOKEN="$dir/sa.token" \
    CCP_KUEUE_BINDING_DSN="$binding_role_dsn" \
    CCP_KUEUE_JOURNAL_DSN="$acceptance_dsn" \
    CCP_KUEUE_DELETE_WORKER_DSN="$delete_dsn" \
    "$smoke" "$@" >"$outfile" 2>"$outfile.err" &
  local pid=$!
  local ready=false
  for _ in $(seq 1 450); do
    if jq -e '(.tombstone_durable == true or (.phase == "successor" and .status == "UNKNOWN" and .target_uid != "")) and .target_uid != ""' "$outfile" >/dev/null 2>&1; then
      ready=true
      break
    fi
    if ! kill -0 "$pid" 2>/dev/null; then
      echo "relist process exited before the journaled delete was durable" >&2
      cat "$outfile.err" >&2 || true
      exit 1
    fi
    sleep 0.2
  done
  if [[ "$ready" != true ]]; then
    kill -9 "$pid" >/dev/null 2>&1 || true
    echo "timed out waiting for the relist delete journal" >&2
    cat "$outfile.err" >&2 || true
    exit 1
  fi
  kill -9 "$pid" 2>/dev/null || true
  set +e
  wait "$pid"
  local code=$?
  set -e
  [[ "$code" -eq 137 ]] || { echo "expected SIGKILL status 137, got $code" >&2; exit 1; }
}

workload_for_job() {
  kubectl -n "$ns" get workloads -o json | jq -c --arg id "$1" '
    [.items[] | select(any(.metadata.ownerReferences[]?; .kind == "Job" and .uid == $id))]
    | if length == 1 then .[0] else empty end'
}

# The disposable harness (not the Worker credential) observes the same
# ClusterQueue on both sides of DELETE. Require a stable queue resourceVersion
# around each workload list; never compare resourceVersions numerically.
relist_quota_snapshot() {
  local phase="$1" q w q2
  q="$(kubectl --request-timeout=10s get clusterqueue ccp-smoke -o json)" || return 1
  w="$(kubectl --request-timeout=10s get workloads -A -o json)" || return 1
  q2="$(kubectl --request-timeout=10s get clusterqueue ccp-smoke -o json)" || return 1
  jq -nce --argjson q "$q" --argjson w "$w" --argjson q2 "$q2" \
    --arg uid "$workload_uid" --arg job "$job_uid" --arg ns "$ns" --arg phase "$phase" '
    def reserved: any(.status.conditions[]?; .type == "QuotaReserved" and .status == "True");
    def admitted: any(.status.conditions[]?; .type == "Admitted" and .status == "True");
    ($w.items | map(select(.metadata.uid == $uid))) as $target |
    ($w.items | map(select(.status.admission.clusterQueue == $q.metadata.name and .metadata.uid != $uid) |
      select(reserved or admitted) | {uid:.metadata.uid,reserved:reserved,admitted:admitted}) | sort_by(.uid)) as $others |
    select($q.metadata.uid == $q2.metadata.uid and $q.metadata.resourceVersion == $q2.metadata.resourceVersion and
      ($q.metadata.uid | type == "string" and length > 0) and
      ($q.metadata.resourceVersion | type == "string" and length > 0) and
      ($w.metadata.resourceVersion | type == "string" and length > 0) and
      ($q.status.admittedWorkloads | type == "number") and ($q.status.reservingWorkloads | type == "number")) |
    select(if $phase == "before" then
      ($target | length == 1 and .[0].metadata.namespace == $ns and
       .[0].status.admission.clusterQueue == $q.metadata.name and (.[0] | reserved and admitted) and
       any(.[0].metadata.ownerReferences[]?; .kind == "Job" and .uid == $job) and
       any(.[0].status.admission.podSetAssignments[]?; (.resourceUsage | type == "object" and length > 0)))
      else ($target | length == 0) end) |
    {queue_uid:$q.metadata.uid,queue_rv:$q.metadata.resourceVersion,workload_list_rv:$w.metadata.resourceVersion,
     workload_uid:$uid,job_uid:$job,admitted_workloads:$q.status.admittedWorkloads,
     reserving_workloads:$q.status.reservingWorkloads,other_reservations:$others,phase:$phase}'
}
relist_quota_converged() {
  jq -se '
    .[0] as $b | .[1] as $a |
    $b.phase == "before" and $a.phase == "after" and
    $a.queue_uid == $b.queue_uid and $a.queue_rv != $b.queue_rv and
    $a.job_uid == $b.job_uid and $a.workload_uid == $b.workload_uid and
    $a.other_reservations == $b.other_reservations and
    $a.admitted_workloads == ($b.admitted_workloads - 1) and
    $a.reserving_workloads == ($b.reserving_workloads - 1)' \
    "$dir/relist-quota-before.json" "$dir/relist-quota-after.json" >/dev/null
}

echo "relist: record a queued Job observation, then stop CCP"
if ! run_relist "$dir/relist-record.json" relist record; then
  cat "$dir/relist-record.json.err" >&2 || true
  exit 1
fi
jq -e '
  .phase == "record" and (.projection == "NOT_READY" or .projection == "UNKNOWN") and
  .result == "RESOURCE_PRESENT" and .status == "UNKNOWN" and .pin_durable == true and
  .allocation_id == "allocation-kind-relist" and .allocation_phase == "PENDING" and
  (.workload_uid | type == "string" and length > 0) and
  (.workload_resource_version | type == "string" and length > 0) and
  (.job_uid | type == "string" and length > 0) and
  (.job_resource_version | type == "string" and length > 0) and
  .job_uid != .workload_uid and
  (.attempts | type == "number" and . >= 1) and
  (.read_sequence | type == "number" and . >= 1) and
  .allocated == false and .active == false and .ready == false and
  .costable == false and .released == false and .release_attested == false and
  .kept_stale == false and .operation_id == "ccp-kind-relist-create"' \
  "$dir/relist-record.json" >/dev/null
job_uid="$(jq -r '.job_uid' "$dir/relist-record.json")"
job_name="$(jq -r '.job_name' "$dir/relist-record.json")"
workload_uid="$(jq -r '.workload_uid' "$dir/relist-record.json")"
recorded_job_rv="$(jq -r '.job_resource_version' "$dir/relist-record.json")"
recorded_workload_rv="$(jq -r '.workload_resource_version' "$dir/relist-record.json")"
[[ -n "$job_uid" && -n "$job_name" && -n "$workload_uid" && -n "$recorded_job_rv" && -n "$recorded_workload_rv" ]] || {
  echo "relist record did not include job and workload identity" >&2
  exit 1
}
[[ "$(kubectl -n "$ns" get job "$job_name" -o jsonpath='{.metadata.uid}')" == "$job_uid" ]] || {
  echo "recorded job uid did not match the live job" >&2
  exit 1
}
# This restart/relist fixture is CPU-only, independent of the preceding DRA fixture.
kubectl -n "$ns" get job "$job_name" -o json | jq -e '
  ((.spec.template.spec.resourceClaims // []) | length) == 0 and
  all(.spec.template.spec.containers[]; ((.resources.claims // []) | length) == 0)' >/dev/null || {
  echo "relist fixture unexpectedly requests DRA devices" >&2; exit 1
}
pin_uid="$(docker exec -e PGPASSWORD=compute-ci "$pg_name" psql -U postgres -d postgres -tA -v ON_ERROR_STOP=1 -c \
  "SELECT job_uid FROM public.kueue_job_create_pins WHERE namespace='ccp-kueue-smoke' AND operation_id='ccp-kind-relist-create'")"
[[ "$pin_uid" == "$job_uid" ]] || { echo "restricted binding pin was not the recorded job" >&2; exit 1; }
[[ "$(docker exec -e PGPASSWORD=compute-ci "$pg_name" psql -U postgres -d postgres -tA -v ON_ERROR_STOP=1 -c \
  "SELECT rolsuper::text FROM pg_roles WHERE rolname='ccp_kueue_job_binding'")" == "false" ]] || {
  echo "ccp_kueue_job_binding is not the restricted login" >&2
  exit 1
}

echo "relist: CCP is stopped; wait for admission and pod placement"
admitted_for_job() {
  workload_for_job "$job_uid" | jq -e --arg uid "$workload_uid" '
    .metadata.uid == $uid and
    any(.status.conditions[]?; .type == "QuotaReserved" and .status == "True") and
    any(.status.conditions[]?; .type == "Admitted" and .status == "True") and
    .status.admission.clusterQueue == "ccp-smoke"' >/dev/null
}
pod_placed_for_job() {
  kubectl -n "$ns" get pods -l "batch.kubernetes.io/controller-uid=$job_uid" -o json | jq -e '
    [.items[] | select((.spec.nodeName // "") != "" and
      any(.status.conditions[]?; .type == "PodScheduled" and .status == "True"))] | length == 1' >/dev/null
}
for _ in $(seq 1 90); do
  if admitted_for_job && pod_placed_for_job; then
    break
  fi
  sleep 2
done
admitted_for_job || { echo "job was not admitted while CCP was stopped" >&2; exit 1; }
pod_placed_for_job || { echo "pod was not scheduled while CCP was stopped" >&2; exit 1; }
# This is the inert CPU pause container, not GPU execution or Allocation READY.
kubectl -n "$ns" wait --for=condition=Ready pod -l "batch.kubernetes.io/controller-uid=$job_uid" --timeout=120s
kubectl -n "$ns" get pods -l "batch.kubernetes.io/controller-uid=$job_uid" -o json | jq -e '
  [.items[] | select(.status.phase == "Running" and
    (.status.containerStatuses | length) == 1 and
    all(.status.containerStatuses[]; .state.running != null))] | length == 1' >/dev/null
kubectl -n "$ns" annotate job "$job_name" ccp.example/relist-watch=dropped --overwrite >/dev/null
live_job_rv="$(kubectl -n "$ns" get job "$job_name" -o jsonpath='{.metadata.resourceVersion}')"
[[ -n "$live_job_rv" && "$live_job_rv" != "$recorded_job_rv" ]] || {
  echo "job resourceVersion did not change while CCP was stopped" >&2
  exit 1
}

echo "relist: restart the Kueue controller and re-list during the window"
kubectl rollout restart -n kueue-system deploy/kueue-controller-manager >/dev/null
CCP_KUEUE_RELIST_RESTART=1
if ! run_relist "$dir/relist-window.json" relist window; then
  cat "$dir/relist-window.json.err" >&2 || true
  exit 1
fi
unset CCP_KUEUE_RELIST_RESTART
jq -e --arg uid "$job_uid" '
  .phase == "window" and .controller_restart == true and .job_uid == $uid and
  (.projection == "NOT_READY" or .projection == "UNKNOWN") and
  (.attempts | type == "number" and . >= 1 and . <= 20) and
  .allocated == false and .active == false and .ready == false and
  .costable == false and .released == false and .release_attested == false' \
  "$dir/relist-window.json" >/dev/null
kubectl rollout status -n kueue-system deploy/kueue-controller-manager --timeout=180s
kubectl wait -n kueue-system deploy/kueue-controller-manager --for=condition=Available --timeout=180s

echo "relist: fresh process converges from the API re-list"
stable_job_rv=""
stable_workload_rv=""
for _ in $(seq 1 15); do
  now_job_rv="$(kubectl -n "$ns" get job "$job_name" -o jsonpath='{.metadata.resourceVersion}')"
  now_workload_rv="$(workload_for_job "$job_uid" | jq -r '.metadata.resourceVersion')"
  if [[ -n "$stable_job_rv" && "$now_job_rv" == "$stable_job_rv" && "$now_workload_rv" == "$stable_workload_rv" && -n "$now_workload_rv" ]]; then
    break
  fi
  stable_job_rv="$now_job_rv"
  stable_workload_rv="$now_workload_rv"
  sleep 2
done
[[ -n "$stable_job_rv" && "$stable_job_rv" != "$recorded_job_rv" && -n "$stable_workload_rv" ]] || {
  echo "live identity was not ready to compare with the recorded observation" >&2
  exit 1
}
export CCP_KUEUE_RELIST_PRIOR="$dir/relist-record.json"
if ! run_relist "$dir/relist-converge.json" relist converge; then
  cat "$dir/relist-converge.json.err" >&2 || true
  exit 1
fi
unset CCP_KUEUE_RELIST_PRIOR
recorded_read="$(jq -r '.read_sequence' "$dir/relist-record.json")"
jq -e --arg uid "$job_uid" --arg workload "$workload_uid" --arg prior_job "$recorded_job_rv" --arg prior_workload "$recorded_workload_rv" --argjson prior_read "$recorded_read" '
  .phase == "converge" and .projection == "NOT_READY" and .status == "UNKNOWN" and
  .job_uid == $uid and .workload_uid == $workload and
  .prior_job_resource_version == $prior_job and .prior_workload_resource_version == $prior_workload and
  .job_resource_version != .prior_job_resource_version and
  .prior_read_sequence == $prior_read and .read_sequence > .prior_read_sequence and
  .stale_rejected == true and .cross_rejected == true and .deduped == true and
  .kept_stale == false and .pin_durable == true and
  (.attempts | type == "number" and . >= 1 and . <= 20) and
  .allocated == false and .active == false and .ready == false and
  .costable == false and .released == false and .release_attested == false and
  (.job_resource_version | type == "string" and length > 0) and
  (.workload_resource_version | type == "string" and length > 0)' \
  "$dir/relist-converge.json" >/dev/null
converge_job_rv="$(jq -r '.job_resource_version' "$dir/relist-converge.json")"
converge_workload_rv="$(jq -r '.workload_resource_version' "$dir/relist-converge.json")"
live_job_rv="$(kubectl -n "$ns" get job "$job_name" -o jsonpath='{.metadata.resourceVersion}')"
live_workload_rv="$(workload_for_job "$job_uid" | jq -r '.metadata.resourceVersion')"
if [[ "$live_job_rv" != "$converge_job_rv" || "$live_workload_rv" != "$converge_workload_rv" ]]; then
  live_job_rv="$(kubectl -n "$ns" get job "$job_name" -o jsonpath='{.metadata.resourceVersion}')"
  live_workload_rv="$(workload_for_job "$job_uid" | jq -r '.metadata.resourceVersion')"
fi
[[ "$live_job_rv" == "$converge_job_rv" && "$live_workload_rv" == "$converge_workload_rv" ]] || {
  echo "converge output does not match a fresh API read" >&2
  exit 1
}
admitted_for_job || { echo "converged job is no longer admitted" >&2; exit 1; }
[[ "$(docker exec -e PGPASSWORD=compute-ci "$pg_name" psql -U postgres -d postgres -tA -v ON_ERROR_STOP=1 -c \
  "SELECT status || '|' || coalesce(provider_resource_uid,'') FROM public.compute_operations WHERE tenant_id='tenant-a' AND compute_operation_id='ccp-kind-relist-create'")" == "UNKNOWN|" ]] || {
  echo "fresh relist process replayed the create journal" >&2
  exit 1
}

echo "relist: recover accepted CREATE by Inspect, without promoting Allocation"
if ! run_relist "$dir/relist-recover-create.json" relist recover-create; then
  cat "$dir/relist-recover-create.json.err" >&2 || true
  exit 1
fi
jq -e --arg uid "$job_uid" --arg name "$job_name" '
  .phase == "recover-create" and .status == "SUCCEEDED" and .result == "RESOURCE_PRESENT" and
  .projection == "NOT_READY" and .pin_durable == true and .job_uid == $uid and .job_name == $name and
  .operation_id == "ccp-kind-relist-create" and
  .allocation_id == "allocation-kind-relist" and .allocation_phase == "PENDING" and
  .allocated == false and .active == false and .ready == false and
  .costable == false and .released == false and .release_attested == false' \
  "$dir/relist-recover-create.json" >/dev/null
# Independent catalog checks: exactly the accepted Workload/Allocation/Operation,
# initial dispatch events, and one typed reconciliation for the live Job UID.
[[ "$(docker exec -e PGPASSWORD=compute-ci "$pg_name" psql -U postgres -d postgres -tA -v ON_ERROR_STOP=1 -c \
  "SELECT w.observed_phase || '|' || a.phase || '|' || o.status || '|' || o.provider_resource_uid
   FROM public.compute_workloads w
   JOIN public.compute_allocations a ON a.tenant_id=w.tenant_id AND a.allocation_id=w.latest_allocation_id AND a.workload_id=w.workload_id
   JOIN public.compute_operations o ON o.tenant_id=a.tenant_id AND o.allocation_id=a.allocation_id AND o.workload_id=w.workload_id AND o.provider_id=a.provider_id
   WHERE w.tenant_id='tenant-a' AND w.workload_id='workload-relist' AND a.allocation_id='allocation-kind-relist' AND o.compute_operation_id='ccp-kind-relist-create'")" == "ACCEPTED|PENDING|SUCCEEDED|$job_uid" ]] || {
  echo "accepted CREATE projection or pinned UID differs from durable rows" >&2; exit 1
}
[[ "$(docker exec -e PGPASSWORD=compute-ci "$pg_name" psql -U postgres -d postgres -tA -v ON_ERROR_STOP=1 -c \
  "SELECT count(*) || '|' || coalesce(min(provider_resource_uid),'') FROM public.compute_resource_observations WHERE tenant_id='tenant-a' AND compute_operation_id='ccp-kind-relist-create' AND operation_result='RESOURCE_PRESENT'")" == "1|$job_uid" ]] || {
  echo "expected exactly one matching provider observation" >&2; exit 1
}
[[ "$(docker exec -e PGPASSWORD=compute-ci "$pg_name" psql -U postgres -d postgres -tA -v ON_ERROR_STOP=1 -c \
  "SELECT count(*) FILTER (WHERE event_type='compute.workload.accepted.v1') || '|' ||
          count(*) FILTER (WHERE event_type='compute.operation.pending.v1') || '|' ||
          count(*) FILTER (WHERE event_type='compute.operation.reconciled.v1')
   FROM public.compute_outbox_events WHERE tenant_id='tenant-a' AND aggregate_id IN ('workload-relist','ccp-kind-relist-create')")" == "1|1|1" ]] || {
  echo "expected exactly three acceptance/reconciliation events" >&2; exit 1
}
echo "workload_kueue_acceptance=PASS postgres=real kind=real accepted_before_apply=true cpu_pod_running=true create=SUCCEEDED allocation=PENDING ready=false physical_gpu=false"

echo "relist: journaled UID-fenced DELETE, then a fresh Inspect"
kubectl -n "$ns" get job "$job_name" -o json | jq '
  .spec |= (
    del(.selector) |
    if .template.metadata.labels == null then . else
      .template.metadata.labels |= del(
        .["batch.kubernetes.io/controller-uid"],
        .["batch.kubernetes.io/job-name"],
        .["controller-uid"],
        .["job-name"]
      )
    end
  ) | {
    apiVersion, kind,
    metadata: {name: .metadata.name, namespace: .metadata.namespace, annotations: .metadata.annotations, labels: .metadata.labels},
    spec: .spec
  }' > "$dir/relist-successor-template.json"
# Independently provision the worker in the disposable PostgreSQL database.
# Never install the candidate through the default migration runner.
docker exec -e PGPASSWORD=compute-ci "$pg_name" psql -U postgres -d postgres -v ON_ERROR_STOP=1 \
  -c "CREATE ROLE ccp_delete_worker NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS" \
  -c "CREATE ROLE ccp_delete_worker_smoke LOGIN PASSWORD 'delete-worker-ci-only' NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS" \
  -c "GRANT ccp_delete_worker TO ccp_delete_worker_smoke WITH INHERIT TRUE, SET FALSE, ADMIN FALSE" >/dev/null
docker exec -i -e PGPASSWORD=compute-ci "$pg_name" psql -U postgres -d postgres -v ON_ERROR_STOP=1 --single-transaction -f - \
  < migrations/candidates/delete_worker_role.sql >/dev/null
if ! run_relist "$dir/relist-accept-delete.json" relist accept-delete; then
  cat "$dir/relist-accept-delete.json.err" >&2 || true
  exit 1
fi
jq -e --arg uid "$job_uid" --arg name "$job_name" '
  .phase == "accept-delete" and .status == "PENDING" and .pin_durable == true and
  .job_uid == $uid and .job_name == $name and .target_uid == $uid and
  .operation_id == "ccp-kind-relist-delete" and .acknowledged == false and .released == false' \
  "$dir/relist-accept-delete.json" >/dev/null
# The DELETE must already be accepted atomically in the new generation;
# the old Allocation is only RELEASING and remains in generation 1.
check_delete_projection() {
  local status="$1"
  [[ "$(docker exec -e PGPASSWORD=compute-ci "$pg_name" psql -U postgres -d postgres -tA -v ON_ERROR_STOP=1 -c \
    "SELECT w.desired_generation || '|' || w.desired_state || '|' || w.observed_phase || '|' ||
            a.desired_generation || '|' || a.phase || '|' || d.desired_generation || '|' ||
            d.status || '|' || (d.allocation_id IS NULL)::text || '|' || d.target_resource_uid || '|' ||
            (SELECT count(*) FROM public.compute_allocations x WHERE x.tenant_id=w.tenant_id AND x.workload_id=w.workload_id)
     FROM public.compute_workloads w
     JOIN public.compute_allocations a ON a.tenant_id=w.tenant_id AND a.allocation_id=w.latest_allocation_id AND a.workload_id=w.workload_id
     JOIN public.compute_operations d ON d.tenant_id=w.tenant_id AND d.workload_id=w.workload_id AND d.provider_id=a.provider_id
     WHERE w.tenant_id='tenant-a' AND w.workload_id='workload-relist' AND a.allocation_id='allocation-kind-relist'
       AND d.compute_operation_id='ccp-kind-relist-delete' AND d.operation_kind='DELETE'")" == "2|DELETE_REQUESTED|RELEASING|1|RELEASING|2|$status|true|$job_uid|1" ]]
}
check_delete_projection PENDING || { echo "delete was not accepted in a new generation before Apply" >&2; exit 1; }
[[ "$(docker exec -e PGPASSWORD=compute-ci "$pg_name" psql -U postgres -d postgres -tA -v ON_ERROR_STOP=1 -c \
  "SELECT count(*) FROM public.compute_outbox_events d
   JOIN public.compute_outbox_events w ON w.event_id=d.causation_id AND w.tenant_id=d.tenant_id AND w.payload=d.payload
   WHERE d.tenant_id='tenant-a' AND d.aggregate_id='ccp-kind-relist-delete' AND d.aggregate_version=1
     AND d.event_type='compute.operation.pending.v1' AND d.payload->>'operation_kind'='DELETE'
     AND d.payload->>'create_operation_id'='ccp-kind-relist-create'
     AND d.payload->>'historical_allocation_id'='allocation-kind-relist'
     AND d.payload->>'desired_generation'='2' AND w.aggregate_id='workload-relist'
     AND w.aggregate_version=2 AND w.event_type='compute.workload.delete_requested.v1'")" == 1 ]] || {
  echo "atomic causal DELETE outbox pair missing" >&2; exit 1
}
# Negative startup checks must run before an executor can dispatch the Job.
for invalid_dsn in "" "$binding_role_dsn" "$journal_dsn" "$worker_dsn"; do
  if worker_dsn="$invalid_dsn" run_relist "$dir/relist-worker-rejected.json" relist recover-delete; then
    echo "DELETE executor accepted missing, unrelated, elevated or unmapped worker credentials" >&2
    exit 1
  fi
  grep -q 'DELETE worker' "$dir/relist-worker-rejected.json.err"
  check_delete_projection PENDING || { echo "rejected executor changed the journal" >&2; exit 1; }
done
docker exec -e PGPASSWORD=compute-ci "$pg_name" psql -U postgres -d postgres -v ON_ERROR_STOP=1 -c \
  "INSERT INTO public.compute_delete_worker_tenants(login_role,login_name,tenant_id)
   SELECT oid,rolname,'tenant-a' FROM pg_catalog.pg_roles WHERE rolname='ccp_delete_worker_smoke'" >/dev/null
[[ "$(kubectl -n "$ns" get job "$job_name" -o jsonpath='{.metadata.uid}')" == "$job_uid" ]] || {
  echo "Job changed before restricted dispatch" >&2; exit 1
}
# Capture the exact admitted Workload before the restricted process mutates it.
quota_before=false
for _ in $(seq 1 60); do
  if relist_quota_snapshot before >"$dir/relist-quota-before.json.tmp"; then
    mv "$dir/relist-quota-before.json.tmp" "$dir/relist-quota-before.json"
    quota_before=true
    break
  fi
  sleep 2
done
[[ "$quota_before" == true ]] || { echo "no stable pre-DELETE quota observation" >&2; exit 1; }
relist_pod_uid="$(kubectl --request-timeout=10s -n "$ns" get pods -o json | jq -er --arg job "$job_uid" '
  [.items[] | select(any(.metadata.ownerReferences[]?; .kind == "Job" and .uid == $job))]
  | if length == 1 then .[0].metadata.uid | select(type == "string" and length > 0) else empty end')"
sigkill_relist "$dir/relist-delete.json" relist delete --hold
jq -e --arg uid "$job_uid" --arg name "$job_name" '
  .phase == "delete" and .status == "UNKNOWN" and .tombstone_durable == true and
  .acknowledged == true and .job_uid == $uid and .job_name == $name and
  .target_uid == $uid and .released == false and .ready == false and
  .operation_id == "ccp-kind-relist-delete"' "$dir/relist-delete.json" >/dev/null
check_delete_projection UNKNOWN || { echo "scoped DELETE did not enter UNKNOWN" >&2; exit 1; }
job_uid_absent() {
  kubectl -n "$ns" get jobs -o json | jq -e --arg uid "$job_uid" 'all(.items[]; .metadata.uid != $uid)' >/dev/null
}
for _ in $(seq 1 90); do
  if job_uid_absent; then
    break
  fi
  sleep 2
done
job_uid_absent || { echo "deleted job uid is still present" >&2; exit 1; }
if ! run_relist "$dir/relist-recover-delete.json" relist recover-delete; then
  cat "$dir/relist-recover-delete.json.err" >&2 || true
  exit 1
fi
jq -e --arg uid "$job_uid" '
  .phase == "recover-delete" and .status == "SUCCEEDED" and .result == "TARGET_ABSENT" and
  .allocation_id == "allocation-kind-relist" and .allocation_phase == "RELEASING" and
  .target_uid == $uid and .absence_observed == true and .sweep_recovered == true and .job_uid == "" and
  .allocated == false and .active == false and .ready == false and
  .costable == false and .released == false and .release_attested == false' \
  "$dir/relist-recover-delete.json" >/dev/null

check_delete_projection SUCCEEDED || { echo "target absence promoted or changed release state" >&2; exit 1; }
# The acceptance/audit login, not the executor, checks the complete evidence.
[[ "$(docker exec -e PGPASSWORD=compute-ci "$pg_name" psql -U postgres -d postgres -tA -v ON_ERROR_STOP=1 -c \
  "SELECT count(*) || '|' || count(*) FILTER (WHERE operation_result='TARGET_ABSENT'
       AND source='kubernetes-https-readonly-unattested' AND adapter_version='kueue-v1beta1-single-pod-v1'
       AND coalesce(provider_resource_uid,'')='' AND coalesce(details->>'ReasonCode','')=''
       AND coalesce(details->>'TargetResourceUID','')=(
         SELECT target_resource_uid FROM public.compute_operations
         WHERE tenant_id='tenant-a' AND compute_operation_id='ccp-kind-relist-delete'))
   FROM public.compute_resource_observations
   WHERE tenant_id='tenant-a' AND compute_operation_id='ccp-kind-relist-delete'")" == "1|1" ]] || {
  echo "TARGET_ABSENT evidence mismatch" >&2; exit 1
}
[[ "$(docker exec -e PGPASSWORD=compute-ci "$pg_name" psql -U postgres -d postgres -tA -v ON_ERROR_STOP=1 -c \
  "SELECT count(*) || '|' || count(*) FILTER (WHERE event_type='compute.operation.reconciled.v1')
   FROM public.compute_outbox_events WHERE tenant_id='tenant-a'
     AND aggregate_type='compute_operation' AND aggregate_id='ccp-kind-relist-delete'")" == "2|1" ]] || {
  echo "DELETE reconciliation event mismatch" >&2; exit 1
}
# A successful operation is not enough: wait for actual controller accounting
# and GC of the original Workload/Pod, without allowing a different reservation
# to explain the decrease in queue counters. This remains CPU-only observation.
quota_after=false
for _ in $(seq 1 60); do
  if relist_quota_snapshot after >"$dir/relist-quota-after.json.tmp"; then
    mv "$dir/relist-quota-after.json.tmp" "$dir/relist-quota-after.json"
    if relist_quota_converged && kubectl --request-timeout=10s -n "$ns" get pods -o json | jq -e \
      --arg pod "$relist_pod_uid" --arg job "$job_uid" '
      all(.items[]; .metadata.uid != $pod and
        (any(.metadata.ownerReferences[]?; .kind == "Job" and .uid == $job) | not))' >/dev/null; then
      quota_after=true
      break
    fi
  fi
  sleep 2
done
[[ "$quota_after" == true ]] || { echo "original workload/pod quota did not converge after DELETE" >&2; exit 1; }
check_delete_projection SUCCEEDED || { echo "quota observation unexpectedly changed Allocation" >&2; exit 1; }
echo "workload_kueue_delete_quota=PASS postgres=real kind=real same_queue_uid=true original_workload_absent=true original_pod_absent=true admitted_delta=-1 reserving_delta=-1 other_reservations_unchanged=true allocation=RELEASING physical_gpu=false"
echo "relist_quota_before=$(cat "$dir/relist-quota-before.json")"
echo "relist_quota_after=$(cat "$dir/relist-quota-after.json")"
echo "workload_kueue_delete_worker=PASS postgres=real kind=real login=tenant_scoped acceptance=separate restart=inspect_only elevated_login=rejected unmapped_login=rejected physical_gpu=false"
echo "workload_kueue_delete=PASS postgres=real kind=real create_generation=1 delete_generation=2 absence=TARGET_ABSENT allocation=RELEASING released=false physical_gpu=false"
echo "workload_kueue_delete_runner=PASS postgres=real kind=real recovery=periodic_scan adapter=inspect_only allocation=RELEASING released=false physical_gpu=false"

echo "relist: same-name successor stays in place"
kubectl apply -f "$dir/relist-successor-template.json" >/dev/null
successor_uid="$(kubectl -n "$ns" get job "$job_name" -o jsonpath='{.metadata.uid}')"
successor_created="$(kubectl -n "$ns" get job "$job_name" -o jsonpath='{.metadata.creationTimestamp}')"
[[ -n "$successor_uid" && "$successor_uid" != "$job_uid" && -n "$successor_created" ]] || {
  echo "relist successor was not a new uid" >&2
  exit 1
}
sigkill_relist "$dir/relist-successor.json" relist successor --hold
jq -e --arg uid "$job_uid" --arg name "$job_name" '
  .phase == "successor" and .status == "UNKNOWN" and .job_name == $name and
  .target_uid == $uid and .released == false and .ready == false' \
  "$dir/relist-successor.json" >/dev/null
if ! run_relist "$dir/relist-recover-successor.json" relist recover-successor; then
  cat "$dir/relist-recover-successor.json.err" >&2 || true
  exit 1
fi
jq -e --arg uid "$job_uid" '
  .phase == "recover-successor" and .status == "MANUAL_REVIEW" and
  .result == "CONFLICT" and .reason_code == "JOB_UID_REPLACED" and
  .target_uid == $uid and .job_uid == "" and
  .ready == false and .released == false and .release_attested == false' \
  "$dir/relist-recover-successor.json" >/dev/null
[[ "$(kubectl -n "$ns" get job "$job_name" -o jsonpath='{.metadata.uid}')" == "$successor_uid" &&
  "$(kubectl -n "$ns" get job "$job_name" -o jsonpath='{.metadata.creationTimestamp}')" == "$successor_created" &&
  -z "$(kubectl -n "$ns" get job "$job_name" -o jsonpath='{.metadata.deletionTimestamp}')" ]] || {
  echo "JOB_UID_REPLACED process deleted or replaced the relist successor" >&2
  exit 1
}
echo "relist_restart_job=$job_uid relist_workload=$workload_uid relist_successor=$successor_uid"
echo "PASS: relist converged from a full API re-list after a dropped watch and Kueue controller restart. TARGET_ABSENT is not Allocation RELEASED."

#!/usr/bin/env bash
# Sourced only by native-batch-process-fixture.sh after real API and DB setup.
# Actual upstream controllers; no physical nodes, kubelet or container runtime.
[[ "${CCP_NATIVE_TEST_ISOLATED:-}" == yes && -x "$kueue_test_bin" && "$CCP_REAL_ROUTE_API" == https://127.0.0.1:* ]] || exit 1
firstid=$wid
cp "$WORK/native-created.json" "$CCP_BATCH_EVIDENCE/kueue-first-created.json"
cp "$WORK/native-job.json" "$CCP_BATCH_EVIDENCE/kueue-first-before.json"
k create namespace kueue-system
k -n kueue-system create serviceaccount kueue-controller-manager
# Isolated test-only controller permission. Not production RBAC evidence.
# The CCP API writer and route-reader remain the independently restricted roles.
k create clusterrolebinding ccp-test-kueue-controller --clusterrole=cluster-admin --serviceaccount=kueue-system:kueue-controller-manager
k -n kueue-system create token kueue-controller-manager --duration=10m >"$WORK/kueue-controller.token"
"$kueue_test_bin" "$CCP_REAL_ROUTE_API" "$WORK/ca.crt" "$WORK/kueue-controller.token" >"$CCP_BATCH_EVIDENCE/kueue-controller.log" 2>&1 &
kueue_pid=$!

# User-facing GET must agree with independently observed native conditions.
# Do not return a provider stage from the journal's CREATE success.
wait_native_observation(){
  local id=$1 state=$2 source=$3 file=$4
  for attempt in $(seq 1 30); do
    if native_curl "$native_url/api/v1/workloads/$id" >"$file" && python - "$file" "$state" "$source" <<'PY'
import json,sys
x=json.load(open(sys.argv[1])); o=x.get("native_observation",{})
ok=(o.get("state")==sys.argv[2] and o.get("source")==sys.argv[3]
    and bool(o.get("observed_at"))==(o.get("source")=="KUBERNETES")
    and not any("provider_resource_uid" in v for v in x.get("operations",[])))
raise SystemExit(0 if ok else 1)
PY
    then return; fi
    [ "$attempt" != 30 ] || { cat "$file"; return 1; }
    sleep 0.5
  done
}

# Observe the original reservation/unsuspension from the actual API, not
# a hand-authored status or a mocked Workload. Then submit with Kueue active.
kueue_observe(){
  local prefix=$1 count=$2 admitted=$3 finished=$4
  for attempt in $(seq 1 90); do
    k -n ccp-route-test get jobs -o json >"$CCP_BATCH_EVIDENCE/$prefix-jobs.json"
    k -n ccp-route-test get workloads -o json >"$CCP_BATCH_EVIDENCE/$prefix-workloads.json"
    k get clusterqueue ccp-route-cq -o json >"$CCP_BATCH_EVIDENCE/$prefix-queue.json"
    if python - "$CCP_BATCH_EVIDENCE" "$prefix" "$count" "$admitted" "$finished" <<'PY'
import json,os,pathlib,sys
d,p=pathlib.Path(sys.argv[1]),sys.argv[2]
count,admitted,finished=map(int,sys.argv[3:])
j=json.load(open(d/(p+'-jobs.json')))['items']
w=json.load(open(d/(p+'-workloads.json')))['items']
q=json.load(open(d/(p+'-queue.json'))).get('status',{})
def cond(o,name):
    return any(c['type']==name and c['status']=='True' for c in o.get('status',{}).get('conditions',[]))
active=[i for i in j if not i['spec']['suspend']]
live=[i for i in w if not cond(i,'Finished')]
allocated=[i for i in live if cond(i,'Admitted') and cond(i,'QuotaReserved')]
ended=[i for i in w if cond(i,'Finished')]
ready=(len(j)==count and len(active)==admitted and len(live)==count
       and len(allocated)==admitted and len(ended)==finished
       and q.get('admittedWorkloads',0)==admitted and q.get('reservingWorkloads',0)==admitted
       and q.get('pendingWorkloads',0)==count-admitted)
for item in allocated:
    reservation=item.get('status',{}).get('admission',{})
    owner=item['metadata'].get('ownerReferences',[])
    ready=ready and reservation.get('clusterQueue')=='ccp-route-cq' and len(owner)==1
    ready=ready and any(o['metadata']['uid']==owner[0]['uid'] for o in active)
    sets=reservation.get('podSetAssignments',[])
    ready=ready and len(sets)==1 and sets[0]['resourceUsage']['cpu']=='125m'
    ready=ready and sets[0]['flavors']['cpu']=='ccp-route-flavor'
ready=ready and all(any(c['type']=='Finished' and c['status']=='True' and c['reason']=='OwnerNotFound' for c in i['status']['conditions']) for i in ended)
cpu=[r['total'] for f in q.get('flavorsReservation',[]) for r in f['resources'] if r['name']=='cpu']
ready=ready and cpu==(['125m'] if admitted else ['0'])
if os.environ.get("CCP_KUEUE_GPU_FIXTURE")=="1":
    gpu=[r['total'] for f in q.get('flavorsReservation',[]) for r in f['resources'] if r['name']=='preview.ccp.example/gpu']
    ready=ready and gpu==(['1'] if admitted else ['0'])
    ready=ready and all(i['spec']['template']['spec'].get('nodeSelector')=={'preview.ccp.example/gpu-model':'a100'} for i in active)
    ready=ready and all(i['status']['admission']['podSetAssignments'][0]['resourceUsage']['preview.ccp.example/gpu']=='1' for i in allocated)
    ready=ready and all(i['status']['admission']['podSetAssignments'][0]['flavors']['preview.ccp.example/gpu']=='ccp-route-flavor' for i in allocated)
    waiting=[i for i in live if not cond(i,'Admitted')]
    ready=ready and all(any(c['type']=='QuotaReserved' and c['status']=='False'
                           and 'preview.ccp.example/gpu' in c.get('message','')
                           for c in i.get('status',{}).get('conditions',[])) for i in waiting)


raise SystemExit(0 if ready else 1)
PY
    then return; fi
    if ! kill -0 "$kueue_pid" 2>/dev/null; then tail -30 "$CCP_BATCH_EVIDENCE/kueue-controller.log"; return 1; fi
    if [ "$attempt" = 90 ]; then tail -30 "$CCP_BATCH_EVIDENCE/kueue-controller.log"; return 1; fi
    sleep 1
  done
}
kueue_observe kueue-first-admitted 1 1 0
echo "Kueue admitted first pinned CCP Job with 125m CPU reservation and configured resource quota"
wait_native_observation "$firstid" KUEUE_ADMITTED KUBERNETES "$CCP_BATCH_EVIDENCE/native-first-admitted.json"

# Remove only the writer's namespace Workload-list grant, not the real
# controller's permissions. The next read must report UNKNOWN rather than
# returning a stale admission result. Restore the exact original fixture rule.
k -n ccp-route-test patch role bounded-batch-writer --type=json -p='[{"op":"remove","path":"/rules/2"}]'
for attempt in $(seq 1 20); do
  if ! writer -n ccp-route-test auth can-i list workloads.kueue.x-k8s.io >/dev/null; then break; fi
  [ "$attempt" != 20 ] || exit 1
  sleep 0.5
done
wait_native_observation "$firstid" UNKNOWN UNKNOWN "$CCP_BATCH_EVIDENCE/native-read-forbidden.json"
k -n ccp-route-test patch role bounded-batch-writer --type=json -p='[{"op":"add","path":"/rules/-","value":{"apiGroups":["kueue.x-k8s.io"],"resources":["workloads"],"verbs":["list"]}}]'
wait_native_observation "$firstid" KUEUE_ADMITTED KUBERNETES "$CCP_BATCH_EVIDENCE/native-read-restored.json"

# Verify directory revocation against the real mTLS request; authorization
# is not cached merely because the API previously returned a live status.
"$PG/psql" -X -v ON_ERROR_STOP=1 -c "UPDATE compute_service_project_grants SET status='REVOKED' WHERE spiffe_id='spiffe://cluster.local/ns/compute-control-panel/sa/native-process-operator'"
code=$(curl --silent --show-error --max-time 5 --cacert "$WORK/native-ca.crt" --cert "$WORK/native-client.crt" --key "$WORK/native-client.key" -o "$CCP_BATCH_EVIDENCE/native-read-revoked.json" -w '%{http_code}' "$native_url/api/v1/workloads/$firstid")
# The existing GET contract hides a now out-of-project Workload with 404.
[ "$code" = 404 ]
python - "$CCP_BATCH_EVIDENCE/native-read-revoked.json" <<'PY'
import json,sys
x=json.load(open(sys.argv[1])); assert x["code"]=="WORKLOAD_NOT_FOUND" and "native_observation" not in x and "workload" not in x
PY
"$PG/psql" -X -v ON_ERROR_STOP=1 -c "UPDATE compute_service_project_grants SET status='ACTIVE' WHERE spiffe_id='spiffe://cluster.local/ns/compute-control-panel/sa/native-process-operator'"
wait_native_observation "$firstid" KUEUE_ADMITTED KUBERNETES "$CCP_BATCH_EVIDENCE/native-read-grant-restored.json"


native_curl -X POST -H 'Content-Type: application/json' -H 'Idempotency-Key: service-task-second' --data "${body/process-task/waiting-task}" "$native_url/api/v1/workloads" >"$WORK/native-second.json"
wid=$(python -c 'import json,sys;print(json.load(open(sys.argv[1]))["workload_id"])' "$WORK/native-second.json")
secondid=$wid
wait_status CREATE "$CCP_BATCH_EVIDENCE/kueue-second-created.json"
kueue_observe kueue-second-waiting 2 1 0
echo "Second accepted CCP Job remains suspended while first owns the only bounded quota"
wait_native_observation "$secondid" WAITING_FOR_QUOTA KUBERNETES "$CCP_BATCH_EVIDENCE/native-second-waiting.json"


# Recreate the service process, then cancel the admitted Job (not the
# waiting Job). The exact CPU quota must move to the waiting workload.
native_stop
mv "$WORK/native-service.log" "$CCP_BATCH_EVIDENCE/kueue-service-before-restart.log"
native_start; native_ready
wid=$firstid
native_curl -X DELETE -H 'Idempotency-Key: kueue-cancel-admitted' "$native_url/api/v1/workloads/$wid" >"$CCP_BATCH_EVIDENCE/kueue-first-cancel-accepted.json"
wait_status DELETE "$CCP_BATCH_EVIDENCE/kueue-first-cancel-result.json"
kueue_observe kueue-second-admitted 1 1 1
echo "CCP cancelled first Job, upstream Kueue finalized its Workload and admitted second Job"
# Retain the exact synthetic target/source operation bindings for cancellation proof.
"$PG/psql" -X -v ON_ERROR_STOP=1 -v wid="$firstid" <<'SQL' >"$CCP_BATCH_EVIDENCE/native-first-journal-fence.txt"
SELECT operation_kind, status, desired_generation, allocation_id, target_resource_id, target_resource_uid, provider_resource_id, provider_resource_uid, provider_id FROM compute_operations WHERE workload_id=:'wid' ORDER BY desired_generation;
SQL
wait_native_observation "$firstid" JOB_DELETION_CONFIRMED JOURNAL "$CCP_BATCH_EVIDENCE/native-first-deleted.json"
wait_native_observation "$secondid" KUEUE_ADMITTED KUBERNETES "$CCP_BATCH_EVIDENCE/native-second-admitted.json"


wid=$secondid
native_curl -X DELETE -H 'Idempotency-Key: kueue-cancel-waiting' "$native_url/api/v1/workloads/$wid" >"$CCP_BATCH_EVIDENCE/kueue-second-cancel-accepted.json"
wait_status DELETE "$CCP_BATCH_EVIDENCE/kueue-second-cancel-result.json"
kueue_observe kueue-all-finished 0 0 2
wait_native_observation "$secondid" JOB_DELETION_CONFIRMED JOURNAL "$CCP_BATCH_EVIDENCE/native-second-deleted.json"

python - "$CCP_BATCH_EVIDENCE" <<'PY'
import json,pathlib,sys
d=pathlib.Path(sys.argv[1])
for n in ('first','second'):
    x=json.load(open(d/('kueue-'+n+'-cancel-result.json')))
    assert len(x['allocations'])==1 and x['allocations'][0]['phase']=='RELEASING'
    assert {(o['operation_kind'],o['status']) for o in x['operations']}=={('CREATE','SUCCEEDED'),('DELETE','SUCCEEDED')}
PY
echo "Actual Kueue queue reservation is zero after both cancellations; physical Allocation release not claimed"
# A separate controlled status-injection fixture, not actual Pod execution.
# The real Kubernetes API stores the terminal Job condition, and GET must
# classify it without promoting CCP Allocation readiness or release.
native_curl -X POST -H 'Content-Type: application/json' -H 'Idempotency-Key: service-terminal-probe' --data "${body/process-task/terminal-probe}" "$native_url/api/v1/workloads" >"$WORK/native-terminal.json"
wid=$(python -c 'import json,sys;print(json.load(open(sys.argv[1]))["workload_id"])' "$WORK/native-terminal.json")
wait_status CREATE "$CCP_BATCH_EVIDENCE/native-terminal-created.json"
wait_native_observation "$wid" KUEUE_ADMITTED KUBERNETES "$CCP_BATCH_EVIDENCE/native-terminal-admitted.json"
name=$(k -n ccp-route-test get jobs -o json | python -c 'import json,sys;j=json.load(sys.stdin)["items"];assert len(j)==1;print(j[0]["metadata"]["name"])')
now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
k -n ccp-route-test patch job "$name" --subresource=status --type=merge -p "$(python -c 'import json,sys;t=sys.argv[1];print(json.dumps({"status":{"active":0,"succeeded":1,"startTime":t,"completionTime":t,"conditions":[{"type":kind,"status":"True","lastProbeTime":t,"lastTransitionTime":t,"reason":"IsolatedConditionFixture","message":"Synthetic terminal status, no Pod executed"} for kind in ["SuccessCriteriaMet","Complete"]]}}))' "$now")"
wait_native_observation "$wid" JOB_SUCCEEDED KUBERNETES "$CCP_BATCH_EVIDENCE/native-terminal-injected-status.json"
k -n ccp-route-test get job "$name" -o json >"$CCP_BATCH_EVIDENCE/native-terminal-injected-job.json"
native_curl -X DELETE -H 'Idempotency-Key: service-terminal-delete' "$native_url/api/v1/workloads/$wid" >"$CCP_BATCH_EVIDENCE/native-terminal-delete-accepted.json"
wait_status DELETE "$CCP_BATCH_EVIDENCE/native-terminal-delete.json"
wait_native_observation "$wid" JOB_DELETION_CONFIRMED JOURNAL "$CCP_BATCH_EVIDENCE/native-terminal-deleted.json"
echo "Real API status projection verified; terminal condition explicitly injected for test only"
native_stop
cp "$WORK/native-service.log" "$CCP_BATCH_EVIDENCE/kueue-service-after-restart.log"
kill "$kueue_pid"; wait "$kueue_pid"; kueue_pid=

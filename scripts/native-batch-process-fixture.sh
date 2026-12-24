#!/usr/bin/env bash
# Sourced only by the disposable test-bounded-batch-envtest.sh harness.
# No kubeconfig, deployment credentials, external cluster, node or Pod.
[[ "${CCP_NATIVE_TEST_ISOLATED:-}" == yes && "${CCP_REAL_ROUTE_API:-}" == https://127.0.0.1:* && "${CCP_PREVIEW_CI_DSN:-}" == postgres://agent@127.0.0.1:*/ccp_preview_ci\?sslmode=disable ]] || {
  echo "isolated native batch harness required" >&2; exit 1;
}
if [ -n "${CCP_NATIVE_EXTRACTED_BINARY:-}" ]; then
  # The caller must first verify/extract the revision-addressed bundle using
  # the trusted candidate verifier. Recheck executable identity here.
  bin="$CCP_NATIVE_EXTRACTED_BINARY"
  revision=$(git -C "$CHECKOUT" rev-parse HEAD)
  [[ "$bin" = /* && -f "$bin" && ! -L "$bin" ]]
  [[ "$("$bin" --version)" == "compute-control-panel candidate-$revision (commit $revision, built "*")" ]]
  echo "Run exact verified extracted native batch binary $revision"
else
  echo "Build native batch binary"
  "$GO" build -o "$WORK/compute-control-panel" ./cmd/compute-control-panel
  bin="$WORK/compute-control-panel"
fi
native_port=$(python -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1]);s.close()')
# Use independent native mTLS trust root, distinct from Kubernetes admin.
openssl req -x509 -newkey rsa:2048 -nodes -subj '/CN=ccp-native-test-ca' -keyout "$WORK/native-ca.key" -out "$WORK/native-ca.crt" -days 1 >/dev/null 2>&1
openssl req -newkey rsa:2048 -nodes -subj '/CN=127.0.0.1' -keyout "$WORK/native-server.key" -out "$WORK/native-server.csr" >/dev/null 2>&1
openssl x509 -req -in "$WORK/native-server.csr" -CA "$WORK/native-ca.crt" -CAkey "$WORK/native-ca.key" -CAcreateserial -out "$WORK/native-server.crt" -days 1 -extfile "$WORK/server.ext" >/dev/null 2>&1
openssl req -newkey rsa:2048 -nodes -subj '/CN=native-operator' -keyout "$WORK/native-client.key" -out "$WORK/native-client.csr" >/dev/null 2>&1
printf 'subjectAltName=URI:spiffe://cluster.local/ns/compute-control-panel/sa/native-process-operator\nextendedKeyUsage=clientAuth\n' >"$WORK/native-client.ext"
openssl x509 -req -in "$WORK/native-client.csr" -CA "$WORK/native-ca.crt" -CAkey "$WORK/native-ca.key" -CAcreateserial -out "$WORK/native-client.crt" -days 1 -extfile "$WORK/native-client.ext" >/dev/null 2>&1
export PGDATABASE=ccp_preview_ci
"$PG/psql" -X -v ON_ERROR_STOP=1 <<'SQL'
CREATE ROLE ccp_native_service_journal LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
CREATE ROLE ccp_native_service_directory LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
GRANT USAGE ON SCHEMA public TO ccp_native_service_journal,ccp_native_service_directory;
GRANT SELECT ON public.compute_service_identities,public.compute_service_project_grants TO ccp_native_service_directory;
GRANT SELECT ON public.schema_migrations,public.compute_providers,public.compute_service_identities,public.compute_service_project_grants TO ccp_native_service_journal;
GRANT UPDATE(updated_at) ON public.compute_providers,public.compute_service_identities,public.compute_service_project_grants TO ccp_native_service_journal;
GRANT SELECT,INSERT ON public.compute_workloads,public.compute_allocations,public.compute_operations,public.compute_outbox_events,public.compute_resource_observations TO ccp_native_service_journal;
GRANT UPDATE(latest_allocation_id,desired_generation,desired_state,observed_phase,version,updated_at) ON public.compute_workloads TO ccp_native_service_journal;
GRANT UPDATE(phase,version,updated_at) ON public.compute_allocations TO ccp_native_service_journal;
GRANT UPDATE(version,fence_token,status,lease_owner,lease_expires_at,provider_resource_id,provider_resource_uid,error_code,manual_review_code,cleanup_required,reconcile_required,updated_at) ON public.compute_operations TO ccp_native_service_journal;
GRANT UPDATE(next_attempt_at) ON public.compute_outbox_events TO ccp_native_service_journal;
INSERT INTO public.compute_service_identities(spiffe_id,tenant_id,service_name) VALUES('spiffe://cluster.local/ns/compute-control-panel/sa/native-process-operator','native-process-ci','compute-control-panel');
INSERT INTO public.compute_service_project_grants(spiffe_id,tenant_id,project_id,granted_by) VALUES('spiffe://cluster.local/ns/compute-control-panel/sa/native-process-operator','native-process-ci','native-project-process','fixture-admin');
SQL
printf '%s\n' "postgres://ccp_native_service_journal@127.0.0.1:$PGPORT/ccp_preview_ci?sslmode=disable" >"$WORK/native-journal.dsn"
printf '%s\n' "postgres://ccp_native_service_directory@127.0.0.1:$PGPORT/ccp_preview_ci?sslmode=disable" >"$WORK/native-directory.dsn"
printf '%s\n' "$CCP_BATCH_BINDING_DSN" >"$WORK/native-binding.dsn"
export CCP_NATIVE_BATCH_CONFIG_FILE="$WORK/native-config.json"
python - "$WORK" "$native_port" <<'PY'
import os,sys,json,pathlib
w=pathlib.Path(sys.argv[1])
g=dict(Subject="spiffe://cluster.local/ns/compute-control-panel/sa/native-process-operator",TenantID="native-process-ci",ProjectID="native-project-process",ProviderID="native-provider-process",PoolID="native-pool-process",CapabilityDigest="")
r=dict(ClusterNamespaceUID=os.environ["CCP_REAL_ROUTE_ANCHOR"],Namespace="ccp-route-test",NamespaceUID=os.environ["CCP_REAL_ROUTE_NS"],LocalQueueName="ccp-route-lq",LocalQueueUID=os.environ["CCP_REAL_ROUTE_LQ"],ClusterQueueName="ccp-route-cq",ClusterQueueUID=os.environ["CCP_REAL_ROUTE_CQ"],FlavorName="ccp-route-flavor",FlavorUID=os.environ["CCP_REAL_ROUTE_FLAVOR"])
c=dict(TenantID=g["TenantID"],ProjectID=g["ProjectID"],ProviderID=g["ProviderID"],PoolID=g["PoolID"],Image=os.environ["CCP_PREVIEW_IMAGE"],ClassID="cpu-process",ClassRevision="v1",ServiceAccount="batch-preview",MaxCPUMilli=1000,MaxMemoryBytes=512*1024*1024,MaxAccelerators=0,MaxDurationSeconds=120,Route=r)
if os.environ.get("CCP_KUEUE_GPU_FIXTURE")=="1":
    c.update(ClassID="gpu-process",MaxAccelerators=1,Accelerator=dict(Vendor="nvidia",Model="A100",ResourceName="preview.ccp.example/gpu"),FlavorNodeLabels={"preview.ccp.example/gpu-model":"a100"})
a=dict(Writer="system:serviceaccount:ccp-route-test:batch-writer",KueueController="system:serviceaccount:kueue-system:kueue-controller-manager",JobController="system:serviceaccount:kube-system:job-controller")
cfg=dict(listen_address="127.0.0.1:"+sys.argv[2],database="ccp_preview_ci",journal_login="ccp_native_service_journal",directory_login="ccp_native_service_directory",journal_dsn_file=str(w/"native-journal.dsn"),directory_dsn_file=str(w/"native-directory.dsn"),binding_dsn_file=str(w/"native-binding.dsn"),trust_domain="cluster.local",server_cert_file=str(w/"native-server.crt"),server_key_file=str(w/"native-server.key"),client_ca_file=str(w/"native-ca.crt"),api_url=os.environ["CCP_REAL_ROUTE_API"],api_ca_file=str(w/"ca.crt"),route_token_file=str(w/"sa.token"),writer_token_file=str(w/"writer.token"),grant=g,**{"class":c},admission=a)
(w/"native-config.json").write_text(json.dumps(cfg))
PY
class_digest=$("$bin" --native-batch-class-digest)
python - "$CCP_NATIVE_BATCH_CONFIG_FILE" "$class_digest" <<'PY'
import json,sys,pathlib
p=pathlib.Path(sys.argv[1]); x=json.loads(p.read_text());x["grant"]["CapabilityDigest"]=sys.argv[2];p.write_text(json.dumps(x))
PY
"$PG/psql" -X -v ON_ERROR_STOP=1 -v class_digest="$class_digest" <<'SQL'
INSERT INTO public.compute_providers(provider_id,cluster_scope,adapter_source,adapter_version,capability_digest)
VALUES('native-provider-process','disposable-envtest','native-batch','v1',:'class_digest');
SQL
"$bin" --render-native-batch-admission >"$WORK/admission.json"
# The observer must have only named read privileges on the policy resources.
python - "$WORK/admission.json" <<'PY' >"$WORK/admission-reader.json"
import json,sys
j=json.load(open(sys.argv[1]));p=[x["metadata"]["name"] for x in j["items"] if x["kind"]=="ValidatingAdmissionPolicy"];b=[x["metadata"]["name"] for x in j["items"] if x["kind"]=="ValidatingAdmissionPolicyBinding"]
base={"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole","metadata":{"name":"ccp-native-admission-reader"},"rules":[{"apiGroups":["admissionregistration.k8s.io"],"resources":["validatingadmissionpolicies"],"resourceNames":p,"verbs":["get"]},{"apiGroups":["admissionregistration.k8s.io"],"resources":["validatingadmissionpolicybindings"],"resourceNames":b,"verbs":["get"]}]}
bind={"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"ccp-native-admission-reader"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"ccp-native-admission-reader"},"subjects":[{"kind":"ServiceAccount","namespace":"ccp-route-test","name":"route-reader"}]}
print(json.dumps({"apiVersion":"v1","kind":"List","items":[base,bind]}))
PY
k create -f "$WORK/admission-reader.json"
# Missing policy is a genuine startup blocker, not just a warning.
if "$bin" --serve-native-batch >"$WORK/native-missing-admission.log" 2>&1; then
  echo "service started without admission policies" >&2; exit 1
fi
grep -q KUBERNETES_ROUTE_OR_ADMISSION_UNAVAILABLE "$WORK/native-missing-admission.log"
k create -f "$WORK/admission.json"
# Envtest has no status controller, so status may remain empty. The
# service runs actual positive and negative server dry-runs before readiness.
k get validatingadmissionpolicies -o json >"$WORK/policy-status.json"
k get validatingadmissionpolicybindings -o json >"$WORK/binding-status.json"
python - "$WORK/policy-status.json" <<'PY'
import json,sys
items=json.load(open(sys.argv[1]))["items"];assert len(items)==2
for i in items:
 assert not i.get("status",{}).get("typeChecking",{}).get("expressionWarnings")
print("admission policies installed; actual API evaluation checked by startup probe")
PY
# The real API must evaluate the installed policy. A valid writer dry-run
# demonstrates admission/cache readiness before starting the daemon.
python - "$CCP_NATIVE_BATCH_CONFIG_FILE" "$WORK/native-job-probe.json" <<'PY'
import json,sys
x=json.load(open(sys.argv[1])); c=x["class"]; g=x["grant"];r=c["Route"]
j={"apiVersion":"batch/v1","kind":"Job","metadata":{"name":"ccp-native-policy-probe","namespace":r["Namespace"],"annotations":{"compute-control-panel.io/batch-class":c["ClassID"],"compute-control-panel.io/batch-class-revision":c["ClassRevision"],"compute-control-panel.io/batch-class-digest":g["CapabilityDigest"]},"labels":{"kueue.x-k8s.io/queue-name":r["LocalQueueName"]}},"spec":{"suspend":True,"parallelism":1,"completions":1,"backoffLimit":0,"activeDeadlineSeconds":30,"template":{"spec":{"serviceAccountName":c["ServiceAccount"],"automountServiceAccountToken":False,"restartPolicy":"Never","containers":[{"name":"ccp-preview","image":c["Image"],"resources":{"requests":{"cpu":"125m","memory":"128Mi"},"limits":{"cpu":"125m","memory":"128Mi"}},"securityContext":{"runAsNonRoot":True,"allowPrivilegeEscalation":False,"capabilities":{"drop":["ALL"]},"seccompProfile":{"type":"RuntimeDefault"}}}]}}}}
if c.get("Accelerator"):
    resources=j["spec"]["template"]["spec"]["containers"][0]["resources"]
    resources["requests"][c["Accelerator"]["ResourceName"]]=resources["limits"][c["Accelerator"]["ResourceName"]]="1"
    j["spec"]["template"]["spec"]["nodeSelector"]=c["FlavorNodeLabels"]
json.dump(j,open(sys.argv[2],"w"))
PY
for attempt in $(seq 1 10); do
  if writer create --dry-run=server --validate=strict -f "$WORK/native-job-probe.json" -o json >"$WORK/native-job-admitted.json" 2>"$WORK/native-job-probe-error.log"; then break; fi
  if [ "$attempt" = 10 ]; then cat "$WORK/native-job-probe-error.log"; exit 1; fi
  sleep 1
done
python - "$WORK/native-job-probe.json" "$WORK/native-job-overcap.json" <<'PY'
import json,sys
j=json.load(open(sys.argv[1]));r=j["spec"]["template"]["spec"]["containers"][0]["resources"];r["requests"]["cpu"]=r["limits"]["cpu"]="2"
json.dump(j,open(sys.argv[2],"w"))
PY
# A valid dry-run alone cannot establish that the admission cache has
# loaded. No real workload request until the negative dry-run is denied.
for attempt in $(seq 1 20); do
  if ! writer create --dry-run=server --validate=strict -f "$WORK/native-job-overcap.json" >"$WORK/native-job-overcap.log" 2>&1 && grep -q 'native batch class admission denied' "$WORK/native-job-overcap.log"; then break; fi
  [ "$attempt" != 20 ] || { echo "native policy did not reject over-capacity dry-run"; exit 1; }
  sleep 1
done
if [ "${CCP_KUEUE_GPU_FIXTURE:-0}" = 1 ]; then
  python - "$WORK/native-job-probe.json" "$WORK/native-gpu-wrong-model.json" "$WORK/native-gpu-overcap.json" <<'PY'
import json,sys,copy
j=json.load(open(sys.argv[1])); wrong=copy.deepcopy(j)
wrong["spec"]["template"]["spec"]["nodeSelector"]["preview.ccp.example/gpu-model"]="foreign"
json.dump(wrong,open(sys.argv[2],"w"))
r=j["spec"]["template"]["spec"]["containers"][0]["resources"]
r["requests"]["preview.ccp.example/gpu"]=r["limits"]["preview.ccp.example/gpu"]="2"
json.dump(j,open(sys.argv[3],"w"))
PY
  for name in native-gpu-wrong-model native-gpu-overcap; do
    if writer create --dry-run=server --validate=strict -f "$WORK/$name.json" >"$CCP_BATCH_EVIDENCE/$name.log" 2>&1; then echo "unsafe GPU placement/quantity admitted" >&2; exit 1; fi
    grep -q 'native batch class admission denied' "$CCP_BATCH_EVIDENCE/$name.log"
  done
fi
# A writer with mutation authority beyond create/get/delete must be rejected
# even when class policies exist. Revoke the temporary test-only excess grant
# before starting the actual process.
k -n ccp-route-test create role native-overbroad-writer --verb=update --resource=jobs.batch
k -n ccp-route-test create rolebinding native-overbroad-writer --role=native-overbroad-writer --serviceaccount=ccp-route-test:batch-writer
for attempt in $(seq 1 20); do if writer -n ccp-route-test auth can-i update jobs.batch >/dev/null; then break; fi; sleep 0.5; done
writer -n ccp-route-test auth can-i update jobs.batch >/dev/null
if "$bin" --serve-native-batch >"$WORK/native-overbroad-writer.log" 2>&1; then
  echo "startup accepted overbroad Kubernetes writer" >&2; exit 1
fi
grep -q KUBERNETES_ROUTE_OR_ADMISSION_UNAVAILABLE "$WORK/native-overbroad-writer.log"
k -n ccp-route-test delete rolebinding native-overbroad-writer
k -n ccp-route-test delete role native-overbroad-writer
for attempt in $(seq 1 20); do if ! writer -n ccp-route-test auth can-i update jobs.batch >/dev/null; then break; fi; sleep 0.5; done
if writer -n ccp-route-test auth can-i update jobs.batch >/dev/null; then echo "writer still overbroad" >&2; exit 1; fi
# Named RBAC grants are tested separately: the collection review alone
# would not see permission to mutate the exact live admission policy.
policy_name=$(python - "$WORK/admission.json" <<'PY'
import json,sys
print(next(i["metadata"]["name"] for i in json.load(open(sys.argv[1]))["items"] if i["kind"]=="ValidatingAdmissionPolicy" and "-job-" in i["metadata"]["name"]))
PY
)
k create clusterrole native-overbroad-policy --verb=patch --resource=validatingadmissionpolicies.admissionregistration.k8s.io --resource-name="$policy_name"
k create clusterrolebinding native-overbroad-policy --clusterrole=native-overbroad-policy --serviceaccount=ccp-route-test:route-reader
for attempt in $(seq 1 20); do if sa auth can-i patch "validatingadmissionpolicies.admissionregistration.k8s.io/$policy_name" >/dev/null; then break; fi; sleep 0.5; done
sa auth can-i patch "validatingadmissionpolicies.admissionregistration.k8s.io/$policy_name" >/dev/null
if sa auth can-i patch validatingadmissionpolicies.admissionregistration.k8s.io >/dev/null; then echo "test expected named grant only" >&2; exit 1; fi
if "$bin" --serve-native-batch >"$WORK/native-overbroad-policy.log" 2>&1; then echo "startup accepted named policy mutation grant" >&2; exit 1; fi
grep -q KUBERNETES_ROUTE_OR_ADMISSION_UNAVAILABLE "$WORK/native-overbroad-policy.log"
k delete clusterrolebinding native-overbroad-policy
k delete clusterrole native-overbroad-policy
for attempt in $(seq 1 20); do if ! sa auth can-i patch "validatingadmissionpolicies.admissionregistration.k8s.io/$policy_name" >/dev/null; then break; fi; sleep 0.5; done
if sa auth can-i patch "validatingadmissionpolicies.admissionregistration.k8s.io/$policy_name" >/dev/null; then echo "observer still overbroad" >&2; exit 1; fi
# Run the actual built process with automatic worker, not an in-process test server.
native_start(){
  "$bin" --serve-native-batch >"$WORK/native-service.log" 2>&1 &
  native_pid=$!
}
native_stop(){
  if [ -n "${native_pid:-}" ]; then kill "$native_pid" 2>/dev/null || true; wait "$native_pid" || true; native_pid=; fi
}
native_url="https://127.0.0.1:$native_port"
native_curl(){ curl --silent --show-error --fail --max-time 5 --cacert "$WORK/native-ca.crt" --cert "$WORK/native-client.crt" --key "$WORK/native-client.key" "$@"; }
native_ready(){
 for i in $(seq 1 40); do
   if native_curl "$native_url/readyz" >/dev/null 2>&1; then return; fi
   if ! kill -0 "$native_pid" 2>/dev/null; then cat "$WORK/native-service.log"; cp "$WORK/policy-status.json" "$WORK/binding-status.json" "$WORK/admission.json" "$CCP_BATCH_EVIDENCE/"; return 1; fi
   sleep 0.5
 done
 cat "$WORK/native-service.log"; return 1
}
for attempt in $(seq 1 6); do
 native_start
 if native_ready; then break; fi
 native_stop
 if [ "$attempt" = 6 ]; then exit 1; fi
 sleep 1
done
body='{"api_version":"compute.platform/v1","project_id":"native-project-process","owner_ref":{"service":"compute-control-panel","resource_type":"batch-task","resource_id":"process-task"},"resources":{"cpu":"0.125","memory":"128Mi"}}'
if [ "${CCP_KUEUE_GPU_FIXTURE:-0}" = 1 ]; then
  body=$(python -c 'import json,sys;x=json.loads(sys.argv[1]); x["resources"]["accelerators"]=[{"vendor":"nvidia","model":"A100","count":1}];print(json.dumps(x,separators=(",",":")))' "$body")
  for wrong in model count; do
    bad=$(python -c 'import json,sys;x=json.loads(sys.argv[1]);x["resources"]["accelerators"][0][sys.argv[2]]="H100" if sys.argv[2]=="model" else 2; print(json.dumps(x))' "$body" "$wrong")
    code=$(curl --silent --show-error --max-time 5 --cacert "$WORK/native-ca.crt" --cert "$WORK/native-client.crt" --key "$WORK/native-client.key" -o "$CCP_BATCH_EVIDENCE/native-gpu-request-$wrong.json" -w '%{http_code}' -X POST -H 'Content-Type: application/json' -H "Idempotency-Key: denied-gpu-$wrong" --data "$bad" "$native_url/api/v1/workloads")
    [ "$code" = 403 ]
  done
  [ "$("$PG/psql" -X -At -v ON_ERROR_STOP=1 -c "SELECT count(*) FROM compute_workloads WHERE tenant_id='native-process-ci'")" = 0 ]
fi
if [ "${CCP_KUEUE_GPU_FIXTURE:-0}" = 1 ]; then
  k patch resourceflavor ccp-route-flavor --type=merge -p='{"spec":{"nodeLabels":{"preview.ccp.example/gpu-model":"foreign"}}}'
fi
native_curl -X POST -H 'Content-Type: application/json' -H 'Idempotency-Key: service-task-key' --data "$body" "$native_url/api/v1/workloads" >"$WORK/native-accept.json"
wid=$(python -c 'import json,sys; print(json.load(open(sys.argv[1]))["workload_id"])' "$WORK/native-accept.json")
wait_status(){
 kind="$1"; out="$2"
 for i in $(seq 1 50); do
  native_curl "$native_url/api/v1/workloads/$wid" >"$out"
  if python - "$out" "$kind" <<'PY'
import sys,json
x=json.load(open(sys.argv[1])); o=[i for i in x["operations"] if i["operation_kind"]==sys.argv[2]]
raise SystemExit(0 if len(o)==1 and o[0]["status"]=="SUCCEEDED" else 1)
PY
  then return; fi
  sleep 0.4
 done
 cat "$out"; cat "$WORK/native-service.log"; return 1
}
if [ "${CCP_KUEUE_GPU_FIXTURE:-0}" = 1 ]; then
  sleep 3
  native_curl "$native_url/api/v1/workloads/$wid" >"$CCP_BATCH_EVIDENCE/native-gpu-drift-state.json"
  k -n ccp-route-test get jobs -o json >"$CCP_BATCH_EVIDENCE/native-gpu-drift-jobs.json"
  python - "$CCP_BATCH_EVIDENCE" <<'PY'
import json,pathlib,sys
d=pathlib.Path(sys.argv[1]); x=json.load(open(d/"native-gpu-drift-state.json"))
assert len(x["operations"])==1 and x["operations"][0]["status"]=="PENDING" and x["operations"][0]["version"]==1
assert not json.load(open(d/"native-gpu-drift-jobs.json"))["items"]
PY
  k patch resourceflavor ccp-route-flavor --type=merge -p='{"spec":{"nodeLabels":{"preview.ccp.example/gpu-model":"a100"}}}'
fi
wait_status CREATE "$WORK/native-created.json"
k -n ccp-route-test get jobs -o json >"$WORK/native-job.json"
python - "$WORK/native-job.json" "$WORK/native-invalid-job.json" <<'PY'
import json,sys
j=json.load(open(sys.argv[1]))["items"];assert len(j)==1 and j[0]["spec"]["suspend"] is True
o=j[0]
p=o["spec"]["template"]["spec"];assert p["containers"][0]["resources"]["requests"]["cpu"]=="125m"
print("actual suspended Job",o["metadata"]["uid"])
# Valid object shape but intentionally wrong immutable class image. Drop
# API-generated metadata/selector so only the native policy rejects the job.
meta=o["metadata"];o["metadata"]={k:meta[k] for k in ("namespace","annotations","labels")};o["metadata"]["name"]="ccp-policy-denial"
o.pop("status",None);o["spec"].pop("selector",None);o["spec"]["template"].pop("metadata",None)
p["containers"][0]["image"]="registry.example.invalid/denied@sha256:"+"b"*64
json.dump(o,open(sys.argv[2],"w"))
PY
if writer create --dry-run=server --validate=strict -f "$WORK/native-invalid-job.json" >"$WORK/native-admission-denial.log" 2>&1; then
 echo "unsafe Job admitted" >&2; exit 1
fi
grep -q 'native batch class admission denied' "$WORK/native-admission-denial.log"
# Exercise POST Pod admission independently: a valid Job-controller Pod
# server dry-run succeeds, and mutation of the container environment is denied.
k -n kube-system create serviceaccount job-controller
cat <<'YAML' | k create -f -
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  namespace: ccp-route-test
  name: native-test-pod-create
rules:
- apiGroups: [""]
  resources: ["pods"]
  verbs: ["create"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  namespace: ccp-route-test
  name: native-test-pod-create
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: native-test-pod-create
subjects:
- kind: ServiceAccount
  namespace: kube-system
  name: job-controller
YAML
k -n kube-system create token job-controller --duration=10m >"$WORK/job-controller.token"
controller(){ "$BINS/kubectl" --kubeconfig=/dev/null --server="$CCP_REAL_ROUTE_API" --certificate-authority="$WORK/ca.crt" --token="$(cat "$WORK/job-controller.token")" --request-timeout=10s "$@"; }
python - "$WORK/native-job.json" "$WORK/native-pod-probe.json" "$WORK/native-invalid-pod.json" <<'PY'
import json,sys
j=json.load(open(sys.argv[1]))["items"][0]
p={"apiVersion":"v1","kind":"Pod","metadata":{"namespace":"ccp-route-test","name":"native-admission-probe","ownerReferences":[{"apiVersion":"batch/v1","kind":"Job","name":j["metadata"]["name"],"uid":j["metadata"]["uid"],"controller":True}]},"spec":j["spec"]["template"]["spec"]}
json.dump(p,open(sys.argv[2],"w"))
p["spec"]["containers"][0]["env"]=[{"name":"INJECTED","value":"denied"}]
json.dump(p,open(sys.argv[3],"w"))
PY
controller create --dry-run=server --validate=strict -f "$WORK/native-pod-probe.json" -o json >"$WORK/native-pod-admitted.json"
if controller create --dry-run=server --validate=strict -f "$WORK/native-invalid-pod.json" >"$WORK/native-pod-denial.log" 2>&1; then
  echo "mutated Pod admitted" >&2; exit 1
fi
grep -q 'native batch class admission denied' "$WORK/native-pod-denial.log"
if [ "${CCP_KUEUE_GPU_FIXTURE:-0}" = 1 ]; then
  python - "$WORK/native-pod-probe.json" "$WORK/native-gpu-wrong-pod.json" <<'PY'
import json,sys
p=json.load(open(sys.argv[1])); p["spec"]["nodeSelector"]["preview.ccp.example/gpu-model"]="foreign"
json.dump(p,open(sys.argv[2],"w"))
PY
  if controller create --dry-run=server --validate=strict -f "$WORK/native-gpu-wrong-pod.json" >"$CCP_BATCH_EVIDENCE/native-gpu-wrong-pod.log" 2>&1; then echo "unsafe GPU Pod admitted" >&2; exit 1; fi
  grep -q 'native batch class admission denied' "$CCP_BATCH_EVIDENCE/native-gpu-wrong-pod.log"
fi
if [ -n "${kueue_test_bin:-}" ]; then
  # Kueue runs this additional lifecycle against the same isolated API,
  # PostgreSQL and real native process. Do not execute the API-only path.
  source "$CHECKOUT/scripts/native-batch-kueue-fixture.sh"
  return
fi
# Restart the REAL service process. The next request uses the durable state,
# and the automatic worker resolves and deletes the exact original Job.
native_stop; mv "$WORK/native-service.log" "$WORK/native-service-first.log"; native_start; native_ready
native_curl -X DELETE -H 'Idempotency-Key: service-delete-key' "$native_url/api/v1/workloads/$wid" >"$WORK/native-delete.json"
wait_status DELETE "$WORK/native-deleted.json"
python - "$WORK/native-deleted.json" <<'PY'
import json,sys
j=json.load(open(sys.argv[1]));assert len(j["allocations"])==1 and j["allocations"][0]["phase"]=="RELEASING"
print("Job removed and journal reconciled; physical release not claimed")
PY
# Live policy binding drift must stop further native CREATE before claim.
binding_name=$(python - "$WORK/admission.json" <<'PY'
import json,sys
print(next(i["metadata"]["name"] for i in json.load(open(sys.argv[1]))["items"] if i["kind"]=="ValidatingAdmissionPolicyBinding" and "-job-" in i["metadata"]["name"]))
PY
)
k delete validatingadmissionpolicybinding "$binding_name"
native_curl -X POST -H 'Content-Type: application/json' -H 'Idempotency-Key: service-blocked-key' --data "${body/process-task/blocked-task}" "$native_url/api/v1/workloads" >"$WORK/native-blocked.json"
blockedid=$(python -c 'import json,sys;print(json.load(open(sys.argv[1]))["workload_id"])' "$WORK/native-blocked.json")
sleep 3
native_curl "$native_url/api/v1/workloads/$blockedid" >"$WORK/native-blocked-state.json"
python - "$WORK/native-blocked-state.json" <<'PY'
import json,sys
x=json.load(open(sys.argv[1])); assert len(x["operations"])==1 and x["operations"][0]["status"]=="PENDING" and x["operations"][0]["version"]==1
PY
k -n ccp-route-test get jobs -o json | python -c 'import json,sys; assert not json.load(sys.stdin)["items"]'
# This synthetic accepted event intentionally remains PENDING; no real Job.
native_stop
cp "$WORK/native-blocked-state.json" "$WORK/native-service.log" "$WORK/native-service-first.log" "$WORK/native-missing-admission.log" "$WORK/native-overbroad-writer.log" "$WORK/native-overbroad-policy.log" "$WORK/native-admission-denial.log" "$WORK/native-job-admitted.json" "$WORK/native-job-overcap.log" "$WORK/native-pod-admitted.json" "$WORK/native-pod-denial.log" "$WORK/native-accept.json" "$WORK/native-created.json" "$WORK/native-deleted.json" "$WORK/native-job.json" "$WORK/policy-status.json" "$CCP_BATCH_EVIDENCE/"

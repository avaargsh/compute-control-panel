#!/usr/bin/env bash
set -euo pipefail
CHECKOUT="${CCP_CHECKOUT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
ROOT="${CCP_ENVTEST_DIR:?set directory with the verified assets and CRDs}"
# Linux amd64, verified envtest 1.36.2 and upstream Kueue 0.21 CRDs.
# No Kubernetes context, running cluster, actual node, Docker or cloud account.
BINS="$ROOT/controller-tools/envtest"
(cd "$ROOT" && sha256sum -c <<'SHA'
6770be17296ef36b656ad84e52b043007fb9a47ba0445c224097323291b1b33b  controller-tools/envtest/kube-apiserver
b8956dc9f7479b1f15c46d03edae5dd9db508932840f91a9818e67717fcb1850  controller-tools/envtest/etcd
1e9045ec32bea85da43de85f0065358529ea7c7a152eca78154fba5b58c27d82  controller-tools/envtest/kubectl
76ae430bb39a1684a3c33e62c2b6f346accc847253178abbb5350117bf32768c  clusterqueues.yaml
fdf4d4d00257afb816e9c440594d155afa548fd54fa2a3eebb057b815d32203a  localqueues.yaml
6088ce5cb75da6ced497ef3f900695fa70219124721ca6def3217bf497d655a0  resourceflavors.yaml
f5c3ee56a832660294eb5ca06506674f1feed0a81046a9d81e5e155994d67a23  workloads.yaml
SHA
)
# Optional actual Kueue controller integration (no kubelet or physical node).
# Use the upstream vendored module at the exact reviewed release commit.
kueue_test_bin=
if [ "${CCP_KUEUE_GPU_FIXTURE:-0}" = 1 ] && [ -z "${CCP_KUEUE_TEST_SOURCE:-}" ]; then
  echo 'GPU fixture requires actual Kueue controller source' >&2
  exit 1
fi
if [ -n "${CCP_KUEUE_TEST_SOURCE:-}" ]; then
  [[ "${CCP_NATIVE_PROCESS_ONLY:-0}" == 1 ]] || { echo 'Kueue controller mode requires CCP_NATIVE_PROCESS_ONLY=1' >&2; exit 1; }
  [[ "$CCP_KUEUE_TEST_SOURCE" = /* ]]
  [[ "$(git -C "$CCP_KUEUE_TEST_SOURCE" rev-parse HEAD)" == 4a96ab96c2a68a43d735d70bf75d2d7f38f47b17 ]]
  [[ -z "$(git -C "$CCP_KUEUE_TEST_SOURCE" status --porcelain --untracked-files=all)" ]]
  # This is a test-only build; no changes to upstream files or CCP's go.mod.
  kueue_build_dir=$(mktemp -d "$ROOT/kueue-build.XXXXXX")
  kueue_test_bin="$kueue_build_dir/controller"
  (
    cd "$CCP_KUEUE_TEST_SOURCE"
    GOTOOLCHAIN=local "${CCP_GO_BIN:?set Go 1.27.5 binary}" build -mod=vendor -p 4 -o "$kueue_test_bin" "$CHECKOUT/scripts/testdata/native-kueue-controller.go"
  ) || { rm -rf "$kueue_build_dir"; exit 1; }
fi
WORK=$(mktemp -d "$ROOT/controlplane.XXXXXX")
PORTS=$(python - <<'PY'
import socket
ss=[socket.socket() for _ in range(3)]
for s in ss: s.bind(('127.0.0.1',0))
print(' '.join(str(s.getsockname()[1]) for s in ss))
PY
)
read -r API ETCD PEER <<<"$PORTS"
"$BINS/etcd" --name ccp-test --data-dir "$WORK/etcd-data" --listen-client-urls "http://127.0.0.1:$ETCD" --advertise-client-urls "http://127.0.0.1:$ETCD" --listen-peer-urls "http://127.0.0.1:$PEER" --initial-advertise-peer-urls "http://127.0.0.1:$PEER" --initial-cluster "ccp-test=http://127.0.0.1:$PEER" >"$WORK/etcd.log" 2>&1 &
epid=$!
apid=
pg_started=false
native_pid=
kueue_pid=
cleanup(){
  if [ -n "${kueue_pid:-}" ]; then kill "$kueue_pid" 2>/dev/null || true; wait "$kueue_pid" 2>/dev/null || true; fi
  if [ -n "${native_pid:-}" ]; then kill "$native_pid" 2>/dev/null || true; wait "$native_pid" 2>/dev/null || true; fi
  if $pg_started; then "$PG/pg_ctl" -D "$WORK/pg-data" -m fast -w stop || true; fi
  if [ -n "$apid" ]; then kill "$apid" 2>/dev/null || true; fi
  kill "$epid" 2>/dev/null || true
  for i in $(seq 1 12); do
    if ! kill -0 "$epid" 2>/dev/null && { [ -z "$apid" ] || ! kill -0 "$apid" 2>/dev/null; }; then break; fi
    sleep 0.5
  done
  if [ -n "$apid" ]; then kill -KILL "$apid" 2>/dev/null || true; fi
  kill -KILL "$epid" 2>/dev/null || true
  wait "$apid" "$epid" 2>/dev/null || true
  rm -rf "$WORK"
  if [ -n "${kueue_build_dir:-}" ]; then rm -rf "$kueue_build_dir"; fi
}
trap cleanup EXIT
cd "$WORK"
umask 077
openssl req -x509 -newkey rsa:2048 -nodes -subj '/CN=ccp-envtest-ca' -keyout ca.key -out ca.crt -days 1 >/dev/null 2>&1
openssl req -newkey rsa:2048 -nodes -subj '/CN=ccp-envtest-admin/O=system:masters' -keyout admin.key -out admin.csr >/dev/null 2>&1
printf 'extendedKeyUsage=clientAuth\n' >client.ext
openssl x509 -req -in admin.csr -CA ca.crt -CAkey ca.key -CAcreateserial -out admin.crt -days 1 -extfile client.ext >/dev/null 2>&1
openssl req -newkey rsa:2048 -nodes -subj '/CN=127.0.0.1' -keyout server.key -out server.csr >/dev/null 2>&1
printf 'subjectAltName=IP:127.0.0.1\nextendedKeyUsage=serverAuth\n' >server.ext
openssl x509 -req -in server.csr -CA ca.crt -CAkey ca.key -CAcreateserial -out server.crt -days 1 -extfile server.ext >/dev/null 2>&1
openssl genrsa -out sa.key 2048 >/dev/null 2>&1
openssl rsa -in sa.key -pubout -out sa.pub >/dev/null 2>&1
"$BINS/kube-apiserver" --etcd-servers="http://127.0.0.1:$ETCD" --bind-address=127.0.0.1 --advertise-address=127.0.0.1 --secure-port="$API" --tls-cert-file="$WORK/server.crt" --tls-private-key-file="$WORK/server.key" --client-ca-file="$WORK/ca.crt" --service-account-issuer="https://ccp.local.invalid" --service-account-signing-key-file="$WORK/sa.key" --service-account-key-file="$WORK/sa.pub" --authorization-mode=RBAC --service-cluster-ip-range=10.96.0.0/24 --cert-dir="$WORK/certs" --enable-bootstrap-token-auth=false >"$WORK/apiserver.log" 2>&1 &
apid=$!
export KUBECONFIG=/dev/null
k(){ "$BINS/kubectl" --kubeconfig=/dev/null --server="https://127.0.0.1:$API" --certificate-authority="$WORK/ca.crt" --client-certificate="$WORK/admin.crt" --client-key="$WORK/admin.key" --request-timeout=10s "$@"; }
echo "Kubernetes control plane startup"
for i in $(seq 1 50); do
 if k get --raw /readyz >/dev/null 2>&1; then break; fi
 sleep 0.5
done
k get --raw /readyz
k version
for resource in clusterqueues localqueues resourceflavors workloads; do k create -f "$ROOT/$resource.yaml"; done
if [ -n "$kueue_test_bin" ]; then
  for resource in admissionchecks cohorts workloadpriorityclasses topologies; do
    k create -f "$CCP_KUEUE_TEST_SOURCE/config/components/crd/bases/kueue.x-k8s.io_${resource}.yaml"
    for attempt in $(seq 1 45); do
      if [ "$(k get "crd/$resource.kueue.x-k8s.io" -o jsonpath='{.status.conditions[?(@.type=="Established")].status}')" = True ]; then break; fi
      [ "$attempt" != 45 ] || exit 1
      sleep 1
    done
  done
fi
for resource in clusterqueues localqueues resourceflavors workloads; do k wait --for=condition=Established "crd/$resource.kueue.x-k8s.io" --timeout=45s; done
k create namespace ccp-route-test
k label namespace ccp-route-test pod-security.kubernetes.io/enforce=restricted
k -n ccp-route-test create serviceaccount batch-preview
k -n ccp-route-test create serviceaccount route-reader
k -n ccp-route-test create serviceaccount batch-writer
cat <<'YAML' | k create -f -
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: bounded-batch-writer
  namespace: ccp-route-test
rules:
- apiGroups: ["batch"]
  resources: ["jobs"]
  verbs: ["get","create","delete"]
- apiGroups: [""]
  resources: ["pods"]
  verbs: ["list"]
- apiGroups: ["kueue.x-k8s.io"]
  resources: ["workloads"]
  verbs: ["list"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: bounded-batch-writer
  namespace: ccp-route-test
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: bounded-batch-writer
subjects:
- kind: ServiceAccount
  namespace: ccp-route-test
  name: batch-writer
YAML
k -n ccp-route-test create token batch-writer --duration=10m >"$WORK/writer.token"
export CCP_BATCH_WRITER_TOKEN="$WORK/writer.token"
# A narrowly scoped reader: only named GETs, no list/create/update/delete.
cat <<'YAML' | k create -f -
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: ccp-route-reader
rules:
- apiGroups: [""]
  resources: ["namespaces"]
  resourceNames: ["kube-system","ccp-route-test"]
  verbs: ["get"]
- apiGroups: ["kueue.x-k8s.io"]
  resources: ["clusterqueues"]
  resourceNames: ["ccp-route-cq"]
  verbs: ["get"]
- apiGroups: ["kueue.x-k8s.io"]
  resources: ["resourceflavors"]
  resourceNames: ["ccp-route-flavor"]
  verbs: ["get"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: ccp-route-reader
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: ccp-route-reader
subjects:
- kind: ServiceAccount
  namespace: ccp-route-test
  name: route-reader
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: ccp-route-local-reader
  namespace: ccp-route-test
rules:
- apiGroups: ["kueue.x-k8s.io"]
  resources: ["localqueues"]
  resourceNames: ["ccp-route-lq"]
  verbs: ["get"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: ccp-route-local-reader
  namespace: ccp-route-test
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: ccp-route-local-reader
subjects:
- kind: ServiceAccount
  namespace: ccp-route-test
  name: route-reader
YAML
cat <<'YAML' | k create -f -
apiVersion: kueue.x-k8s.io/v1beta2
kind: ResourceFlavor
metadata:
  name: ccp-route-flavor
spec: {}
---
apiVersion: kueue.x-k8s.io/v1beta2
kind: ResourceFlavor
metadata:
  name: ccp-route-foreign
spec: {}
---
apiVersion: kueue.x-k8s.io/v1beta2
kind: ClusterQueue
metadata:
  name: ccp-route-cq
spec:
  namespaceSelector: {}
  resourceGroups:
  - coveredResources: ["cpu", "memory", "preview.ccp.example/gpu"]
    flavors:
    - name: ccp-route-flavor
      resources:
      - name: cpu
        nominalQuota: 8
      - name: memory
        nominalQuota: 16Gi
      - name: preview.ccp.example/gpu
        nominalQuota: 4
---
apiVersion: kueue.x-k8s.io/v1beta2
kind: LocalQueue
metadata:
  name: ccp-route-lq
  namespace: ccp-route-test
spec:
  clusterQueue: ccp-route-cq
YAML
if [ -n "$kueue_test_bin" ]; then
  if [ "${CCP_KUEUE_GPU_FIXTURE:-0}" = 1 ]; then
    # Synthetic extended resource; CPU and memory are deliberately plentiful.
    k patch clusterqueue ccp-route-cq --type=json -p='[{"op":"replace","path":"/spec/resourceGroups/0/flavors/0/resources/2/nominalQuota","value":"1"}]'
    k patch resourceflavor ccp-route-flavor --type=merge -p='{"spec":{"nodeLabels":{"preview.ccp.example/gpu-model":"a100"}}}'
  else
    k patch clusterqueue ccp-route-cq --type=json -p='[{"op":"replace","path":"/spec/resourceGroups/0/flavors/0/resources/0/nominalQuota","value":"125m"}]'
  fi
fi
k -n ccp-route-test create token route-reader --duration=10m >"$WORK/sa.token"
# Capture administrative pins separately. Token stays in disposable path.
export CCP_REAL_ROUTE_API="https://127.0.0.1:$API" CCP_REAL_ROUTE_CA="$WORK/ca.crt" CCP_REAL_ROUTE_TOKEN="$WORK/sa.token"
export CCP_REAL_ROUTE_ANCHOR=$(k get ns kube-system -o jsonpath='{.metadata.uid}')
export CCP_REAL_ROUTE_NS=$(k get ns ccp-route-test -o jsonpath='{.metadata.uid}')
export CCP_REAL_ROUTE_LQ=$(k -n ccp-route-test get localqueue ccp-route-lq -o jsonpath='{.metadata.uid}')
export CCP_REAL_ROUTE_CQ=$(k get clusterqueue ccp-route-cq -o jsonpath='{.metadata.uid}')
export CCP_REAL_ROUTE_FLAVOR=$(k get resourceflavor ccp-route-flavor -o jsonpath='{.metadata.uid}')
# Verify actual token RBAC, not admin or impersonation.
sa(){ "$BINS/kubectl" --kubeconfig=/dev/null --server="$CCP_REAL_ROUTE_API" --certificate-authority="$WORK/ca.crt" --token="$(cat "$WORK/sa.token")" --request-timeout=10s "$@"; }
sa get resourceflavor ccp-route-flavor -o name
for cmd in 'get resourceflavors' 'get resourceflavor ccp-route-foreign'; do
 if sa $cmd; then echo "unexpected RBAC success: $cmd"; exit 1; fi
done
if sa -n ccp-route-test create job denied --image=example.invalid/noop --dry-run=server; then echo "unexpected Job create permission"; exit 1; fi
cd "$CHECKOUT"
export GOTOOLCHAIN=local GOCACHE="${GOCACHE:-$WORK/gocache}" GOMODCACHE="${GOMODCACHE:-$WORK/gomodcache}"
GO="${CCP_GO_BIN:?set Go 1.27.5 binary}"
PG="${CCP_PG_BIN:?specify PostgreSQL 16 bin}"
SHARE="${CCP_PG_SHARE:?specify PostgreSQL 16 share}"
PGPORT=$(python -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1]);s.close()')
"$PG/initdb" -D "$WORK/pg-data" -L "$SHARE" --auth=trust --no-locale -E UTF8 -U agent >"$WORK/pg-init.log"
"$PG/pg_ctl" -D "$WORK/pg-data" -l "$WORK/pg-server.log" -o "-h 127.0.0.1 -p $PGPORT -c unix_socket_directories='' -c fsync=on" -w start
pg_started=true
export PGHOST=127.0.0.1 PGPORT PGUSER=agent PGDATABASE=postgres
# Explicit local DSNs: never read a deployment credential.
"$PG/psql" -X -v ON_ERROR_STOP=1 -c 'SELECT version();'
for role in ccp_provider_audit_owner ccp_host_identity_guard_owner ccp_host_session_guard_owner; do
  "$PG/psql" -X -v ON_ERROR_STOP=1 -c "CREATE ROLE $role NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS"
done
for role in ccp_host_session_writer ccp_kueue_job_binding ccp_dra_receipt_ingest; do
  "$PG/psql" -X -v ON_ERROR_STOP=1 -c "CREATE ROLE $role LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS"
done
DATABASE_URL="postgres://agent@127.0.0.1:$PGPORT/postgres?sslmode=disable" MIGRATIONS_DIR="$CHECKOUT/migrations" "$GO" run ./cmd/migrate >"$WORK/migration.log" 2>&1
"$PG/psql" -X -v ON_ERROR_STOP=1 -c "SELECT count(*) FROM schema_migrations"
"$PG/createdb" --template=postgres ccp_preview_ci
export CCP_PREVIEW_CI_DSN="postgres://agent@127.0.0.1:$PGPORT/ccp_preview_ci?sslmode=disable"
# Official pause index digest verified separately. No image is pulled/run.
export CCP_PREVIEW_IMAGE="registry.k8s.io/pause@sha256:ee6521f290b2168b6e0935a181d4cff9be1ac3f505666ef0e3c98fae8199917a"

# Establish actual writer list readiness, including the CRD's watch cache.
writer(){ "$BINS/kubectl" --kubeconfig=/dev/null --server="$CCP_REAL_ROUTE_API" --certificate-authority="$WORK/ca.crt" --token="$(cat "$WORK/writer.token")" --request-timeout=10s "$@"; }
for attempt in $(seq 1 30); do
 if writer get --raw /apis/kueue.x-k8s.io/v1beta2/namespaces/ccp-route-test/workloads >"$WORK/workloads-ready.json" && writer get --raw /api/v1/namespaces/ccp-route-test/pods >"$WORK/pods-ready.json"; then break; fi
 sleep 1
done
writer get --raw /apis/kueue.x-k8s.io/v1beta2/namespaces/ccp-route-test/workloads
writer get --raw /api/v1/namespaces/ccp-route-test/pods
k get nodes -o json | python -c 'import sys,json; assert not json.load(sys.stdin)["items"]'
export CCP_BATCH_BINDING_DSN="postgres://ccp_kueue_job_binding@127.0.0.1:$PGPORT/ccp_preview_ci?sslmode=disable"
if [ "${CCP_NATIVE_PROCESS_ONLY:-0}" != 1 ]; then
"$GO" test -race -count=1 -v -run '^TestBoundedBatchJobRealDependencies$' ./internal/store/postgres | tee "$WORK/batch-test.log"
grep -q '^--- PASS: TestBoundedBatchJobRealDependencies' "$WORK/batch-test.log"
"$GO" test -race -count=1 -v -run '^TestNativeBatchRealMTLSLifecycle$' ./internal/httpapi | tee "$WORK/native-batch-test.log"
grep -q '^--- PASS: TestNativeBatchRealMTLSLifecycle' "$WORK/native-batch-test.log"

DATABASE_URL="$CCP_PREVIEW_CI_DSN" "$GO" test -race -count=1 -v -run '^Test(AcceptedCreateWakeupCandidatePostgres|CreateWakeupTransactionFenceCandidatePostgres|AcceptedCreateCallerCandidateConcurrentPG|AcceptedDeleteCallerCandidatePG|AcceptWorkloadDeleteAtomicAndReconcilesWithoutRelease)$' ./internal/store/postgres | tee "$WORK/wakeup-regression.log"
grep -q '^--- PASS: TestCreateWakeupTransactionFenceCandidatePostgres' "$WORK/wakeup-regression.log"
fi
mkdir -p "$CCP_BATCH_EVIDENCE"
export CCP_NATIVE_TEST_ISOLATED=yes
source "$CHECKOUT/scripts/native-batch-process-fixture.sh"
unset CCP_NATIVE_TEST_ISOLATED
k get nodes -o json >"$WORK/nodes-after.json"
k -n ccp-route-test get pods -o json >"$WORK/pods-after.json"
k -n ccp-route-test get jobs -o json >"$WORK/jobs-after.json"
python - "$WORK" <<'PYTEST'
import json,sys,pathlib
d=pathlib.Path(sys.argv[1])
for name in ['nodes','pods','jobs']:
 assert not json.load(open(d/(name+'-after.json')))['items'], name
print("no nodes, no Pods, no remaining Jobs")
PYTEST
mkdir -p "$CCP_BATCH_EVIDENCE"
cp "$WORK/nodes-after.json" "$WORK/pods-after.json" "$WORK/jobs-after.json" "$CCP_BATCH_EVIDENCE/"
if [ "${CCP_NATIVE_PROCESS_ONLY:-0}" != 1 ]; then
  cp "$WORK/batch-test.log" "$WORK/native-batch-test.log" "$WORK/wakeup-regression.log" "$CCP_BATCH_EVIDENCE/"
fi

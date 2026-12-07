#!/usr/bin/env bash
# Real cross-service (PG16 + Kueue/JobSet in disposable Kind) acceptance.
# This deliberately exercises a fixture-only previous Allocation release.
# It does not prove physical GPU allocation/release or execute a PD workload.
set -Eeuo pipefail
[[ "${CCP_DISPOSABLE_KIND_SMOKE:-}" == 1 ]] || exit 2
[[ "$(kubectl config current-context)" == kind-ccp-kueue-smoke ]] || exit 2
for tool in kubectl jq go docker kind helm git python3 sha256sum; do command -v "$tool" >/dev/null || exit 2; done
for key in CCP_PD_KIND_ADMIN_DSN CCP_PD_KIND_BINDING_DSN CCP_PD_KIND_API_URL CCP_PD_KIND_CA_PATH CCP_PD_KIND_POD_PG_HOST; do
  [[ -n "${!key:-}" ]] || { echo "missing $key (disposable fixture)" >&2; exit 2; }
done
ns=ccp-pd-paired-smoke
actor="system:serviceaccount:$ns:ccp-pd-staging"
[[ "$(kubectl auth can-i create jobsets.jobset.x-k8s.io -n "$ns" --as="$actor")" == yes ]] || exit 2
[[ "$(kubectl auth can-i get jobsets.jobset.x-k8s.io -n "$ns" --as="$actor")" == yes ]] || exit 2
for verb in patch update delete; do
  [[ "$(kubectl auth can-i "$verb" jobsets.jobset.x-k8s.io -n "$ns" --as="$actor")" == no ]] || {
    echo "FAIL: staging ServiceAccount can $verb JobSets" >&2; exit 1;
  }
done

tmp="$(mktemp -d)"
revision="$(git rev-parse --verify HEAD)"
[[ "$revision" =~ ^[a-f0-9]{40}$ ]] || exit 2
cleanup_image="ccp-pd-cleanup:ci-$revision"
image_created=false
image_container=""
cleanup() {
  rc=$?
  if [[ -n "$image_container" ]]; then docker rm "$image_container" >/dev/null || rc=1; fi
  if [[ "$image_created" == true ]]; then docker image rm "$cleanup_image" >/dev/null || rc=1; fi
  rm -rf "$tmp" || rc=1
  exit "$rc"
}
trap cleanup EXIT
if docker image inspect "$cleanup_image" >/dev/null 2>&1; then
  echo "refusing to overwrite an existing cleanup image" >&2; exit 2
fi
git archive "$revision" | docker build -f Dockerfile.pd-cleanup \
  --build-arg "CCP_SOURCE_REVISION=$revision" --build-arg SOURCE_DATE_EPOCH=0 -t "$cleanup_image" -
image_created=true
test "$(docker image inspect --format '{{.Config.User}} {{index .Config.Labels "org.opencontainers.image.revision"}}' "$cleanup_image")" = "65532:65532 $revision"
test "$(docker run --rm --network none "$cleanup_image" --version)" = "ccp-pd-cleanup $revision (commit $revision, built 1970-01-01T00:00:00Z)"
# Import exactly the bytes that will be delivered; never rebuild after testing.
image_id="$(docker image inspect --format '{{.Id}}' "$cleanup_image")"
[[ "$image_id" =~ ^sha256:[0-9a-f]{64}$ ]] || exit 1
docker save -o "$tmp/cleanup-image.tar" "$cleanup_image"
git diff --quiet HEAD -- charts/ccp-pd-cleanup
mkdir "$tmp/chart"
helm package charts/ccp-pd-cleanup --destination "$tmp/chart"
chart_archives=("$tmp"/chart/*.tgz)
[[ "${#chart_archives[@]}" -eq 1 && -f "${chart_archives[0]}" ]] || exit 1
chart="${chart_archives[0]}"
image_archive_digest="$(sha256sum "$tmp/cleanup-image.tar" | cut -d ' ' -f1)"
chart_digest="$(sha256sum "$chart" | cut -d ' ' -f1)"
kind load image-archive "$tmp/cleanup-image.tar" --name ccp-kueue-smoke

(umask 077; kubectl -n "$ns" create token ccp-pd-staging --duration=15m >"$tmp/token")
[[ -s "$tmp/token" && -s "$CCP_PD_KIND_CA_PATH" ]] || exit 1
receipt="$tmp/receipt.json"
go test -c -o "$tmp/pd-stage-process.test" ./internal/pdstaging
go build -trimpath -o "$tmp/ccp-pd-cleanup" ./cmd/ccp-pd-cleanup

# The test reuses a signed synthetic PD fixture, canonical PG
# Promotion/Operation journal, actual K8s API with only staging permissions,
# restricted and catalog-attested PostgreSQL binding login, and Inspect-first.
DATABASE_URL="$CCP_PD_KIND_ADMIN_DSN" \
CCP_PD_KIND_BINDING_DSN="$CCP_PD_KIND_BINDING_DSN" \
CCP_PD_KIND_API_URL="$CCP_PD_KIND_API_URL" \
CCP_PD_KIND_CA_PATH="$CCP_PD_KIND_CA_PATH" \
CCP_PD_KIND_TOKEN_PATH="$tmp/token" \
CCP_PD_KIND_NAMESPACE="$ns" \
CCP_PD_KIND_RECEIPT_PATH="$receipt" \
CCP_PD_KIND_STAGE_BINARY="$tmp/pd-stage-process.test" \
CCP_DISPOSABLE_KIND_SMOKE=1 \
  go test -count=1 -timeout 90s -run '^TestPDPostgresKubeJobSetGolden$' -v ./internal/store/postgres

[[ -s "$receipt" ]] || { echo "FAIL: cross-service Go test skipped/no evidence" >&2; exit 1; }
jq -e '
  (.intent_id|type=="string" and length==64) and
  (.uid|type=="string" and length>0) and
  .operation_status=="SUCCEEDED" and .allocation_phase=="PENDING" and
  .lost_ack_unknown==true and .actual_sigkill==true and .canonical_stage==true and .inspect_first==true and
  .physical_gpu_verified==false and .driver_prepared==false and .cost_final==false
' "$receipt" >/dev/null || { echo "FAIL: untrusted cross-service receipt" >&2; exit 1; }

intent="$(jq -er '.intent_id' "$receipt")"
uid="$(jq -er '.uid' "$receipt")"
actual="$(kubectl -n "$ns" get jobsets.jobset.x-k8s.io -o json |
  jq -cer --arg intent "$intent" '
    [.items[] | select(.metadata.annotations["compute-control-panel.io/pd-intent-id"]==$intent)] |
    if length==1 then .[0] else empty end')" || {
  echo "FAIL: expected exactly one UID-pinned real JobSet" >&2; exit 1;
}
jq -e --arg uid "$uid" --arg intent "$intent" '
  .metadata.uid==$uid and
  .metadata.annotations["compute-control-panel.io/pd-intent-id"]==$intent and
  .metadata.annotations["kueue.x-k8s.io/admission-gated-by"]=="compute-control-panel.io/pd-activation" and
  .spec.suspend==true and
  ([.spec.replicatedJobs[] | {name,replicas}] | sort_by(.name)) ==
    [{"name":"decode","replicas":1},{"name":"prefill","replicas":1}] and
  all(.spec.replicatedJobs[];
    .template.spec.template.spec.containers|length==1) and
  all(.spec.replicatedJobs[];
    .template.spec.template.spec.containers[0].image=="registry.k8s.io/pause:3.10") and
  all(.spec.replicatedJobs[];
    .template.spec.template.spec.resourceClaims[0].resourceClaimTemplateName=="pd-gpu")
' <<< "$actual" >/dev/null || {
  echo "FAIL: signed PD staged JobSet has unsafe or changed shape" >&2; exit 1;
}
jsname="$(jq -er '.metadata.name' <<< "$actual")"
kubectl -n "$ns" get pods -o json |
  jq -e --arg js "$jsname" '[.items[] |
    select(.metadata.labels["jobset.sigs.k8s.io/jobset-name"]==$js)] | length==0' >/dev/null || {
  echo "FAIL: gated JobSet created runnable Pods before approval" >&2; exit 1;
}
echo "pd_pg_kube_golden=$(jq -c . "$receipt")"
echo "PASS: one signed PD Intent, PostgreSQL lease, real JobSet API/UID pin, actual SIGKILL, expired lease UNKNOWN, Inspect-first and Operation-only recovery; GPU READY/RELEASED/FINAL unproven"

# Only the disposable fixture controller/admin provisions this per-name
# identity. The staging ServiceAccount is never granted DELETE.
kubectl create -f - <<YAML
apiVersion: v1
kind: ServiceAccount
metadata: {name: ccp-pd-cleanup, namespace: $ns}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: ccp-pd-cleanup, namespace: $ns}
rules:
- apiGroups: ["jobset.x-k8s.io"]
  resources: ["jobsets"]
  resourceNames: ["$jsname"]
  verbs: ["get", "delete"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: ccp-pd-cleanup, namespace: $ns}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: ccp-pd-cleanup}
subjects:
- {kind: ServiceAccount, name: ccp-pd-cleanup, namespace: $ns}
YAML
cleanup_actor="system:serviceaccount:$ns:ccp-pd-cleanup"
cleanup_auth=(--as="$cleanup_actor" --as-group=system:serviceaccounts
  --as-group="system:serviceaccounts:$ns" --as-group=system:authenticated)
resource=jobsets.jobset.x-k8s.io
for verb in get delete; do
  [[ "$(kubectl auth can-i "$verb" "$resource/$jsname" -n "$ns" "${cleanup_auth[@]}")" == yes ]] || exit 1
  [[ "$(kubectl auth can-i "$verb" "$resource/ccp-pd-unrelated" -n "$ns" "${cleanup_auth[@]}")" == no ]] || exit 1
  [[ "$(kubectl auth can-i "$verb" "$resource/$jsname" -n default "${cleanup_auth[@]}")" == no ]] || exit 1
done
for verb in create list watch deletecollection; do
  [[ "$(kubectl auth can-i "$verb" "$resource" -n "$ns" "${cleanup_auth[@]}")" == no ]] || exit 1
done
for verb in patch update; do
  [[ "$(kubectl auth can-i "$verb" "$resource/$jsname" -n "$ns" "${cleanup_auth[@]}")" == no ]] || exit 1
done
[[ "$(kubectl auth can-i delete "$resource/$jsname" -n "$ns" --as="$actor" \
  --as-group=system:serviceaccounts --as-group="system:serviceaccounts:$ns" \
  --as-group=system:authenticated)" == no ]] || exit 1
(umask 077; kubectl -n "$ns" create token ccp-pd-cleanup --duration=15m >"$tmp/cleanup-token")
[[ -s "$tmp/cleanup-token" ]] || exit 1

# Do not patch or manufacture JobSet status. Require real controller status
# plus two actual suspended child Jobs before permitting the cleanup probe.
inert_status() {
  jq -e --arg uid "$uid" '
    .metadata.uid==$uid and .metadata.generation==1 and
    .metadata.deletionTimestamp==null and .spec.suspend==true and
    .status.executionAttempts==null and
    ([(.status.replicatedJobsStatus // [])[] | {name,active,suspended}] | sort_by(.name)) ==
      [{"name":"decode","active":0,"suspended":1},{"name":"prefill","active":0,"suspended":1}]
  ' >/dev/null
}
controller_ready=false
for _ in $(seq 1 30); do
  actual="$(kubectl -n "$ns" get "$resource/$jsname" -o json)"
  if inert_status <<< "$actual" && kubectl -n "$ns" get jobs -o json |
    jq -e --arg uid "$uid" '
      [.items[] | select(any(.metadata.ownerReferences[]?; .kind=="JobSet" and .uid==$uid))] |
      length==2 and all(.[]; .spec.suspend==true and (.status.active // 0)==0)
    ' >/dev/null; then
    controller_ready=true
    break
  fi
  sleep 1
done
if [[ "$controller_ready" != true ]]; then
  jq -c '{generation:.metadata.generation,suspend:.spec.suspend,status:.status}' <<< "$actual" >&2
  echo "FAIL: actual controller never established inert cleanup status" >&2
  exit 1
fi

# Preserve only the fixture specification; never copy its UID/RV/status.
jq '{apiVersion,kind,metadata:{name:.metadata.name,namespace:.metadata.namespace,
  labels:.metadata.labels,annotations:.metadata.annotations},spec}' <<< "$actual" >"$tmp/successor.json"

run_cleanup() {
  local mode="$1" result_file="$tmp/cleanup-$1.json"
  DATABASE_URL="$CCP_PD_KIND_ADMIN_DSN" \
  CCP_PD_KIND_BINDING_DSN="$CCP_PD_KIND_BINDING_DSN" \
  CCP_PD_KIND_API_URL="$CCP_PD_KIND_API_URL" \
  CCP_PD_KIND_CA_PATH="$CCP_PD_KIND_CA_PATH" \
  CCP_PD_KIND_CLEANUP_TOKEN_PATH="$tmp/cleanup-token" \
  CCP_PD_KIND_CLEANUP_BINARY="$tmp/ccp-pd-cleanup" \
  CCP_PD_KIND_CLEANUP_IMAGE="$cleanup_image" \
  CCP_PD_KIND_CLEANUP_CHART="$chart" \
  CCP_PD_KIND_POD_PG_HOST="$CCP_PD_KIND_POD_PG_HOST" \
  CCP_PD_KIND_NAMESPACE="$ns" \
  CCP_PD_KIND_RECEIPT_PATH="$receipt" \
  CCP_PD_KIND_JOBSET_NAME="$jsname" \
  CCP_PD_KIND_CLEANUP_MODE="$mode" \
  CCP_PD_KIND_CLEANUP_RECEIPT_PATH="$result_file" \
  CCP_DISPOSABLE_KIND_SMOKE=1 \
    go test -count=1 -timeout 180s -run '^TestPDPostgresKubeJobSetCleanup$' -v ./internal/store/postgres
  [[ -s "$result_file" ]] || { echo "FAIL: no cleanup receipt" >&2; exit 1; }
  jq -e --arg uid "$uid" --arg mode "$mode" '
    .uid==$uid and .mode==$mode and .durable_tombstone==true and
    .cleanup_operation_status=="SUCCEEDED" and .canonical_cleanup==true and
    .cleanup_sigkill==($mode=="delete") and .worker_sweep==($mode=="delete") and
    .historical_recovery==($mode=="delete") and .restricted_journal==($mode=="delete") and
    .installed_worker==($mode=="delete") and .graceful_shutdown==($mode=="delete") and
    .kubernetes_deployment==($mode=="delete") and
    .allocation_phase=="PENDING" and .physical_gpu_verified==false and
    .released==false and .driver_unprepared==false and .cost_final==false and
    (if $mode=="delete" then .result=="TARGET_ABSENT"
     else .result=="CONFLICT" and .reason=="PD_JOBSET_UID_REPLACED" end)
  ' "$result_file" >/dev/null
  echo "pd_pg_kube_inert_cleanup_${mode}=$(jq -c . "$result_file")"
}
run_cleanup delete
remaining="$(kubectl -n "$ns" get "$resource/$jsname" --ignore-not-found -o name)"
[[ -z "$remaining" ]] || exit 1
# Independently verify the actual old UID's descendants, not merely API ACK.
gc_complete=false
for _ in $(seq 1 30); do
  if kubectl -n "$ns" get jobs,workloads.kueue.x-k8s.io -o json |
    jq -e --arg uid "$uid" '
      [.items[] | select(any(.metadata.ownerReferences[]?; .kind=="JobSet" and .uid==$uid))] |
      length==0
    ' >/dev/null; then
    gc_complete=true
    break
  fi
  sleep 1
done
[[ "$gc_complete" == true ]] || { echo "FAIL: original JobSet descendants remain" >&2; exit 1; }

# The fixture admin creates an exact same-name successor. The separate
# cleanup process must detect the old UID mismatch and preserve it.
kubectl create -f "$tmp/successor.json"
successor_uid="$(kubectl -n "$ns" get "$resource/$jsname" -o jsonpath='{.metadata.uid}')"
[[ -n "$successor_uid" && "$successor_uid" != "$uid" ]] || exit 1
run_cleanup replay
kubectl -n "$ns" get "$resource/$jsname" -o json |
  jq -e --arg uid "$successor_uid" '.metadata.uid==$uid and .metadata.deletionTimestamp==null and .spec.suspend==true' >/dev/null || exit 1
echo "pd_pg_kube_inert_cleanup=PASS named_rbac=true cross_process_pin=true canonical_cleanup=true actual_cleanup_sigkill=true worker_sweep=true historical_recovery=true restricted_journal=true installed_worker=true graceful_shutdown=true kubernetes_deployment=true foreground_gc=true successor_preserved=true allocation_released=false physical_gpu_verified=false"

# Independently require all four fault receipts; ordinary Go tests skip this
# opt-in suite, so a missing receipt cannot be accepted as success.
fault_receipt="$tmp/fault-receipt.json"
DATABASE_URL="$CCP_PD_KIND_ADMIN_DSN" \
CCP_PD_KIND_BINDING_DSN="$CCP_PD_KIND_BINDING_DSN" \
CCP_PD_KIND_API_URL="$CCP_PD_KIND_API_URL" \
CCP_PD_KIND_CA_PATH="$CCP_PD_KIND_CA_PATH" \
CCP_PD_KIND_TOKEN_PATH="$tmp/token" \
CCP_PD_KIND_NAMESPACE="$ns" \
CCP_PD_KIND_STAGE_BINARY="$tmp/pd-stage-process.test" \
CCP_PD_KIND_FAULT_RECEIPT_PATH="$fault_receipt" \
CCP_DISPOSABLE_KIND_SMOKE=1 \
  go test -count=1 -timeout 240s -run '^TestPDPostgresKubeJobSetFaults$' -v ./internal/store/postgres
[[ -s "$fault_receipt" ]] || { echo "FAIL: PD fault matrix did not execute" >&2; exit 1; }
jq -e '
  .outcomes=={"pre-post":"MANUAL_REVIEW","post-before-pin":"UNKNOWN","replacement":"MANUAL_REVIEW","binding-disconnect":"UNKNOWN"} and
  .physical_gpu_verified==false and .allocation_ready==false and .released==false and .cost_final==false
' "$fault_receipt" >/dev/null
echo "pd_pg_kube_fault_matrix=$(jq -c . "$fault_receipt")"

# The artifact is optional outside CI. Only explicit disposable acceptance
# can produce it, after all cleanup and staging fault receipts have passed.
if [[ -n "${CCP_PD_CANDIDATE_OUTPUT:-}" ]]; then
  [[ "$CCP_PD_CANDIDATE_OUTPUT" == /* ]] || exit 2
  # The producer checks the actual copied payload against both pre-test digests.
  test "$(docker image inspect --format '{{.Id}}' "$cleanup_image")" = "$image_id"
  image_container="$(docker create "$cleanup_image")"
  docker cp "$image_container:/usr/local/bin/ccp-pd-cleanup" "$tmp/installed-cleanup-binary"
  docker rm "$image_container" >/dev/null
  image_container=""
  python3 -B scripts/pd-cleanup-candidate.py create --source "$revision" \
    --image-id "$image_id" --arch "$(go env GOARCH)" --image "$tmp/cleanup-image.tar" \
    --chart "$chart" --binary "$tmp/installed-cleanup-binary" --output "$CCP_PD_CANDIDATE_OUTPUT" \
    --expect-image-digest "$image_archive_digest" --expect-chart-digest "$chart_digest"
  # Bind the producer checksum to the subsequent independent reload gate.
  if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
    checksums_digest="$(sha256sum "$CCP_PD_CANDIDATE_OUTPUT/SHA256SUMS" | cut -d ' ' -f1)"
    [[ "$checksums_digest" =~ ^[0-9a-f]{64}$ ]] || exit 1
    printf 'cleanup-checksums-sha256=%s\n' "$checksums_digest" >> "$GITHUB_OUTPUT"
  fi
fi

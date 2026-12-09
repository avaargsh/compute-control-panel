# Kueue read-only observer: in-cluster smoke (NOT Golden E2E)

Evidence level: **Code + TLS mock tests only** until a real cluster run produces immutable, reviewed logs and an accepted observation manifest.

This slice offers a one-shot, read-only Kubernetes API inspection of an **existing** Job pinned to `namespace/name/UID`. The `kueue-observe` command **cannot create Jobs**, patch Kueue admission, mark a Compute Allocation READY, verify GPU device assignment, prove quota release, or finalize deletion. It does not replace the historical kind + Kueue + Fake GPU Golden Path. A separate library CREATE and DELETE path is described at the end of this document and is not this command.

## Trusted input and minimal ServiceAccount

Use a disposable namespace for the test, for example `tenant-a`, and grant only the three API reads already used by `internal/provider/kueue_reader.go`:

```yaml
apiVersion: v1
kind: ServiceAccount
metadata:
  name: ccp-kueue-observer
  namespace: tenant-a
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: ccp-kueue-observer
  namespace: tenant-a
rules:
- apiGroups: ["batch"]
  resources: ["jobs"]
  verbs: ["get"]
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
  name: ccp-kueue-observer
  namespace: tenant-a
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: ccp-kueue-observer
subjects:
- kind: ServiceAccount
  name: ccp-kueue-observer
  namespace: tenant-a
```

The source cluster and namespace must be operator-approved; the command does **not** authorize the Job owner or make a tenant-to-namespace policy decision itself. Bind this Role only to the test namespace. No verbs for `create/update/patch/delete`, no DRA or Node permissions, and no cluster-wide `ClusterRole`.

## Run a pinned image inside a test Pod

Build the binary from the chosen exact source commit:

```bash
go build -trimpath -o kueue-observe ./cmd/kueue-observe
./kueue-observe --help  # offline: shows required flags without credentials
```

Package that binary into a non-root container image using your deployment pipeline and record its immutable digest. In a test Pod, use `serviceAccountName: ccp-kueue-observer` with the projected token/CA mount enabled. Do not use the control-plane API credential or a general cluster-admin kubeconfig.

The binary's command is:

```text
/kueue-observe \
  --tenant tenant-a \
  --workload workload-a \
  --generation 7 \
  --namespace tenant-a \
  --job job-a \
  --uid <EXACT_KUBERNETES_JOB_UID>
```

It reads `KUBERNETES_SERVICE_HOST` and `KUBERNETES_SERVICE_PORT_HTTPS` from Kubernetes and uses the mounted `/var/run/secrets/kubernetes.io/serviceaccount/{ca.crt,token}` files. Token content is not output or persisted, and rotated projected tokens are read on each API GET.

Output is a JSON `KueueJobCollection` with a structural stage `UNPROVEN`, `KUEUE_ADMITTED`, or `POD_PLACED`. Provenance source remains explicitly `kubernetes-https-readonly-unattested`. **POD_PLACED does not prove device assignment or Allocation READY.** For contradictory, forbidden, missing or stale resources, the command returns nonzero and emits no successful observation JSON.

## Acceptance evidence needed before next stage

Record source commit and image digest; cluster and Kueue versions; namespace and ServiceAccount role; Job UID/resourceVersion; Kueue Workload UID/resourceVersion and `Admitted` condition; Pod UID/resourceVersion and Node binding; timestamp plus API errors. Run at least: queued without Pod; admitted without Node binding; scheduled Pod without GPU device claim; Job recreation with different UID; token rotation; revoked RBAC; invalid CA; lost API response. All mismatches must remain `UNPROVEN` or return a nonzero error.

Further required before #33 can close: version-pinned kind/Kueue/Fake GPU installation, wiring the Job pin into the durable Workload and Operation journal, unknown/lost-ACK recovery of that journal, single-authority finalizers, Kueue quota release, and independently verified device release. Migration 0014 persists only the adapter CREATE pin and DELETE tombstone. Unit TLS tests and this command are **not** real-cluster E2E.

## CREATE and DELETE then observe (NOT Golden E2E)

`provider.KueueJobAdapter` is a library slice only. It is not mounted on a production HTTP handler, it does not run inside `kueue-observe`, and it does not close #33.

`Apply(CREATE)` posts one suspended `batch/v1` Job into the adapter's configured namespace and pins the Job UID returned by the API in the adapter binding store. The Job carries the tenant, workload, and desired-generation annotations the reader already checks, plus operation, digest, idempotency, and provider annotations. It has no Kueue queue label, no second Kueue Workload object, no finalizer, and no GPU or DRA request. A lost, unreadable, or unexpected create response returns `ErrAcknowledgementLost` and does not write a pin. The pin is written only from that acknowledged UID. It is not reconstructed from the Job name or annotations.

`NewKueueJobAdapter` keeps a private in-memory store. A freshly constructed adapter that cannot load that store stays fail-closed: `Apply` returns `ErrAcknowledgementLost` without another POST, and `Inspect` returns `OperationInProgress` with no resource UID so the durable operation remains `UNKNOWN`. A freshly constructed adapter that loads the same store treats an identical CREATE replay as idempotent when the live Job UID matches the stored pin and `exactSuspendedJobSpec` still holds. `Inspect` then returns `ResourcePresent` with that pinned UID. A same-name successor with a different UID is `JOB_UID_REPLACED`; the stored pin is the trusted UID, and the successor is left in place. `POD_PLACED` remains Job presence, not Allocation READY.

The binding store is the adapter-facing lineage for this CREATE pin and for the DELETE tombstone. `MemoryKueueJobBindingStore` is process-local. It outlives one adapter only when the same value is passed to `NewKueueJobAdapterWithBindings`, and it is gone when that process is gone. `PostgresKueueJobBindingStore` is the durable backend for the same interface. Migration `0014_kueue_job_binding.sql` stores one create-pin row and one delete-tombstone row, each keyed by namespace, tenant id, and operation id. A row holds the Job name, Job UID, the request fingerprint `sameRequest` compares, and timestamps. A tombstone also holds the acknowledged flag. SQL enforces the unique key, a non-empty UID, and rejects rewriting that UID, deleting or truncating the row, and moving acknowledged from true back to false. An identical put is idempotent. A different UID, name, or request fingerprint is `ErrOperationConflict`. Acknowledgement stays true. Reads are namespace-scoped. A database error is returned to the adapter, which fails closed. The error is not treated as a missing row, `OPERATION_NOT_APPLIED_FINAL`, or `TARGET_ABSENT`. A missing row means there is no pin or tombstone: CREATE stays unbound, and a DELETE 404 stays `MISSING_AUTHORITATIVE_OPERATION`.

The Go restart test for that backend still stays inside one test process. It opens adapter A on one database connection, discards that adapter, the store, and the connection, then opens a new connection, a new `PostgresKueueJobBindingStore`, and adapter B. That test is not a SIGKILL of a separate operating-system process. Adapter B replays the same CREATE with no second POST, and `Inspect` returns `ResourcePresent` for the pinned UID. A same-name successor is `JOB_UID_REPLACED` and is left in place. An acknowledged DELETE is `TARGET_ABSENT` after the new connection. An unacknowledged tombstone is still stored: B re-GETs and does not delete a different UID. A lost CREATE acknowledgement writes no row, so B does not adopt the Job. A closed database makes the next `Apply` and `Inspect` return an error.

The disposable kind job is a separate-process proof of that same store, and only of that store. It starts PostgreSQL 16 in a disposable container on the runner, applies the checksummed migrations, including the `ccp_kueue_job_binding` grants in migration 0015, and runs `cmd/kueue-provider-smoke` `durable` phases as separate operating-system processes. Each process calls `NewServiceAccountKueueJobAdapterWithBindings` with `PostgresKueueJobBindingStore` and `CCP_KUEUE_BINDING_DSN`. The no-argument smoke path is unchanged: one Pod, and an explicit private memory store passed to `NewServiceAccountKueueJobAdapterWithBindings`. It does not call the in-cluster constructor. Process A applies CREATE and is SIGKILLed (`kill -9`) after the create-pin row is durable. Process B, a new process with the same DSN, replays that CREATE. The namespace still has exactly one Job, with the pinned UID and the original creation timestamp, so the replay did not POST a second Job. A further process inspects and reports `ResourcePresent` for that UID. Process C applies the UID-fenced DELETE and is SIGKILLed after the acknowledged tombstone is durable. Process D replays that DELETE. A further process inspects and reports `TARGET_ABSENT` only for that stored UID. The script then creates a same-name successor out of band, not through the adapter. A fresh process reports `JOB_UID_REPLACED` and leaves that successor's UID and creation timestamp unchanged. A fresh process with an empty `CCP_KUEUE_BINDING_DSN` stops before it builds an adapter. A fresh process whose database is unreachable still builds the adapter, and Apply, Inspect, and DELETE all return errors: it does not adopt the successor and it does not delete it. The database login in this job is a disposable superuser. It is not the trusted `ccp_kueue_job_binding` role, and `NewServiceAccountKueueJobAdapter` would refuse it. The job is not production HTTP wiring.

The same disposable cluster also runs a withinClusterQueue preemption case on a separate ClusterQueue whose quota fits one queued Job. A low WorkloadPriorityClass Job is submitted with `NewQueuedServiceAccountKueueJobAdapter` and the `ccp_kueue_job_binding` login, then a high WorkloadPriorityClass Job is submitted through that same constructor. Kueue sets Evicted reason Preempted and Preempted reason InClusterQueue, with QuotaReserved false and Admitted false. `ProjectKueuePreemptedWorkload` records that as `NOT_READY`. `allocated`, `active`, `ready`, `costable`, and `released` stay false. Kubernetes resourceVersion stays an opaque string and is compared only for equality. A snapshot from an earlier CCP read cannot replace the fenced preempted snapshot, even when its resourceVersion text differs. The two Jobs keep distinct UIDs and pins. A later process deletes only those Job UIDs through the journaled UID-fenced DELETE. A fresh process Inspects `TARGET_ABSENT`. Same-name successors are left in place. Preemption is not Allocation RELEASED.

The same disposable cluster also runs an admission-versus-placement case. After the node is tainted `ccp-kueue-smoke/unplaceable=true:NoSchedule`, a fresh process calls `NewQueuedServiceAccountKueueJobAdapter` with the `ccp_kueue_job_binding` login from migration 0015. That constructor refuses the superuser DSN. The process submits one queued Job through the existing opt-in path. Kueue reserves quota and admits its Workload. The Pod is created and stays unscheduled because it does not tolerate the taint. `ProjectAdmissionWithoutPlacement` records the Workload namespace, name, UID, and resourceVersion, the quota reservation, and the Job and Pod UIDs separately from node binding. The projection phase is `NOT_READY`. `allocated`, `active`, `ready`, `costable`, and `released` stay false. A later process deletes only that Job UID with the existing UID precondition. Another process Inspects and reports `TARGET_ABSENT` for that UID. The script then creates a same-name successor outside the adapter. Inspect reports `JOB_UID_REPLACED` and leaves the successor UID and creation timestamp unchanged. `TARGET_ABSENT` is still not Allocation RELEASED.

The same disposable job also runs `journal` phases against the real ComputeOperation journal. Those phases do not add an operation-journal migration. Process A creates one suspended Job, persists that CREATE as `UNKNOWN`, and is SIGKILLed. A fresh process runs only `Worker.RecoverUnknown`, which Inspects and records `RESOURCE_PRESENT` for the pinned UID. After that, process A issues a UID-fenced DELETE of that same suspended Job through the CA-pinned ServiceAccount API, persists the DELETE operation as `UNKNOWN` with the acknowledged tombstone, and is SIGKILLed. A fresh process builds a new PostgreSQL repository and adapter and runs only `Worker.RecoverUnknown`. That recovery persists one `TARGET_ABSENT` observation whose `TargetResourceUID` is the deleted UID, plus the reconciliation outbox event. The DELETE `SUCCEEDED` row leaves `compute_operations.provider_resource_uid` null; that column is not the tombstone and this smoke does not read it as one. Recovery does not call `Apply`, so it does not issue a second DELETE. An empty DSN stops before an adapter is built. An unreachable DSN fails the journal read and leaves the DELETE `UNKNOWN` with no observation. After the name is absent, the script creates a same-name successor out of band and records a second DELETE of the original UID without calling Kubernetes. Inspect-only recovery of that operation is `JOB_UID_REPLACED` / `MANUAL_REVIEW`. The successor's UID and creation timestamp stay in place. **`TARGET_ABSENT` is still not Allocation RELEASED, Kueue quota release, or device or claim deallocation, and it does not close #33 or #32.**

`NewKueueJobAdapter` is the explicit in-memory constructor for tests and fakes. `NewServiceAccountKueueJobAdapter` is the in-cluster constructor. It opens `PostgresKueueJobBindingStore` from a binding DSN and never substitutes the memory store. An empty DSN, an unreachable database, a missing binding schema, or a connected role with broader privileges than migration 0015 grants fails closed at construction. Provision `ccp_kueue_job_binding` before that migration as `LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS`. The migration grants `SELECT` and `INSERT` on both binding tables, `UPDATE (updated_at)` on the pin table, and `UPDATE (acknowledged, updated_at)` on the tombstone table, plus `EXECUTE` on the two guard functions. The pin column grant exists because PostgreSQL 16 requires `UPDATE` on one column for `SELECT ... FOR UPDATE`. The pin guard rejects every `UPDATE`, so that column cannot be rewritten. The login has no DDL and no privileges on Provider, Allocation, Workload, Operation, or Evidence tables. Each connection pins `search_path` to `pg_catalog, public, pg_temp`, so `pg_temp` is not searched first, and the binding SQL stays schema-qualified. The startup check attests the connected login's effective privileges, not only the role name. These tables are not wired to a production HTTP handler or `kueue-observe`. `cmd/kueue-provider-smoke` reaches them through the disposable `durable`, `journal`, `admission`, and `preemption` phases. The `admission` and `preemption` phases call `NewQueuedServiceAccountKueueJobAdapter` with the restricted login. The `durable` and `journal` phases still pass the disposable superuser DSN to the unchecked store constructor. `compute_operations.provider_resource_uid` is not this pin: a CREATE row records a provider UID only after `SUCCEEDED`, and that success already required the pin. A DELETE `SUCCEEDED` row does not record one. This slice does not register Providers, drain them, or settle cost liability. It does not attest a signed receipt, and it does not admit, unsuspend, or schedule the Job. **`TARGET_ABSENT` is still not Allocation RELEASED, Kueue quota release, or device or claim deallocation.** #33 and #32 stay open.

`Apply(DELETE)` GETs that Job and deletes it only when the object UID is the request's target UID. When the store still has the CREATE pin, that pin must be the same UID. The DELETE body is a Kubernetes `DeleteOptions` UID precondition, so a later object that reused the name is not deleted. A different UID or desired-generation annotation is `ErrOperationConflict` (`JOB_UID_REPLACED` or `RESOURCE_GENERATION_SUPERSEDED`). A lost, unreadable, or unexpected server response returns `ErrAcknowledgementLost` and records an unacknowledged tombstone when the intended UID was already known. The next `Apply` or `Inspect` re-GETs and will not delete a different UID, including after a new adapter loads that unacknowledged tombstone. HTTP 400, 401, 403, and 422 are `ErrInvalidRequest` and do not record a tombstone. After a delete acknowledgement, a replay does not create a Job and does not issue another DELETE. A new adapter that loads the same store makes the same replay.

`Inspect` after that stored tombstone reports `TARGET_ABSENT` for a 404 of that name and stored UID, including when a new adapter loads the store. A 404 with no stored CREATE pin and no stored DELETE tombstone stays `MISSING_AUTHORITATIVE_OPERATION`, not `OPERATION_NOT_APPLIED_FINAL`, and not proof that CREATE never happened or that the Job never existed. **`TARGET_ABSENT` is not Allocation cleanup proof, Kueue quota release, device or claim deallocation, or closure of #33.** It is also not Provider drain or reclamation. CREATE still writes no finalizer.

`Inspect` for CREATE reuses `KubernetesObservationReader.Collect`. `UNPROVEN`, `KUEUE_ADMITTED`, and `POD_PLACED` are structural Job observations. **POD_PLACED is not Allocation READY.** Absence of the Job on a CREATE inspect is a conflict, not proof that CREATE never happened.

Use a different ServiceAccount and Role from `ccp-kueue-observer`. `create` and `delete` are the only mutable verbs. Do not add these rules to the read-only observer Role, and do not grant `update`, `patch`, `watch`, or cluster-admin:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: ccp-kueue-job-creator
  namespace: tenant-a
rules:
- apiGroups: ["batch"]
  resources: ["jobs"]
  verbs: ["create", "get", "delete"]
- apiGroups: [""]
  resources: ["pods"]
  verbs: ["list"]
- apiGroups: ["kueue.x-k8s.io"]
  resources: ["workloads"]
  verbs: ["list"]
```

List Pods and Kueue Workloads are the same reads the observer already performs, so Inspect can classify a later admission without promoting readiness. No Kueue CR self-scheduling, DRA, cost ledger, or #39 billing-trust work is in this slice. A TLS mock that returns 201 or 200 is not a kind/Kueue/Fake GPU Golden Path.


## Optional exact queue-identity proof (PR #87)

The library method `KubernetesObservationReader.ObserveQueueBinding` is a separate **read-only, structurally attested** queue-mapping check, not part of the `kueue-observe` CLI or an Allocation lifecycle/finance write path. An authorized controller must supply a pinned `KueueQueueBindingQuery` with the Job scope and **expected LocalQueue and ClusterQueue names and UIDs** from a trusted policy or registry. A tenant-provided name/UID is not an authoritative QuotaBinding.

The method first uses the existing Job/Workload/Pod observation and then GETs the exact Kueue Workload, namespaced LocalQueue and cluster-scoped ClusterQueue. It verifies `Workload.spec.queueName -> LocalQueue.spec.clusterQueue -> Workload.status.admission.clusterQueue` (when quota is reserved), and checks exact resource UIDs/resourceVersions. All three queue-path objects are re-read; the Job is read again, and a stale/missing/rewritten identity fails closed. The returned `ClusterQueue.Namespace` is intentionally empty because ClusterQueue is cluster-scoped.

**Additional narrow RBAC required only by clients that invoke this optional library method:** extend that client's namespace Role with `get` on `workloads` and `localqueues` in `kueue.x-k8s.io`; separately grant `get` on `clusterqueues` through a cluster-scoped ClusterRole restricted to the expected `resourceNames` and bind it only to the observer's dedicated ServiceAccount. Do not grant mutating verbs or apply these permissions to other tenants indiscriminately. The existing `kueue-observe` command and its three-read Role remain unchanged.

The method does **not** authenticate the cluster independently, resolve a server-owned Tenant/Project/Pool QuotaBinding, verify ResourceFlavor object identities, provide a single transactional Kubernetes snapshot, or attest DRA/device-plugin allocation or release. It cannot mark Allocation READY/RELEASED or UsageInterval FINAL. CI TLS-mock tests and disposable CPU-only kind tests do not constitute real GPU evidence.

## Kueue v0.21.0 CRD migration preflight (read-only)

Kueue [v0.21.0 release notes](https://github.com/kubernetes-sigs/kueue/releases/tag/v0.21.0)
remove the v1beta1 API. The upstream
[migration script at v0.21.0](https://github.com/kubernetes-sigs/kueue/blob/v0.21.0/hack/migrate-to-v1beta2.sh)
identifies eleven affected resource kinds; a CRD update is rejected if its
storedVersions still references the removed version. This CCP preflight
does **not** invoke the migration script, patch CRDs, or establish that all
stored objects have been rewritten.

From an independently approved cluster context, have an operator with existing
CRD list access capture a complete JSON snapshot. The checker never contacts
Kubernetes and must not be used to expand the namespace-scoped observer's RBAC.

~~~bash
# Set CCP_REVIEWED_CONTEXT to the independently verified source.
set -o pipefail
: "${CCP_REVIEWED_CONTEXT:?set the reviewed context}"
kubectl --context "$CCP_REVIEWED_CONTEXT" --request-timeout=30s get crds -o json \
  | python3 -B .github/scripts/kueue_crd_preflight.py --check storage-metadata
~~~

The report is deliberately split into three checks. The mandatory `--check`
option selects the exit-status scope (0 = CLEAR, 1 = HOLD, 2 = invalid/incomplete
input). No CLEAR means upgrade approval.

| Check | CLEAR means only |
| --- | --- |
| `storage-metadata` | All eleven pinned migration CRDs exist and are established, with v1beta2 as the served storage version and v1beta2 as the sole storedVersions entry; no additional Kueue CRD references v1beta1. |
| `current-reader-crd-served` | Workload, LocalQueue and ClusterQueue CRDs are established and declare v1beta1 as served. Not a live API request or RBAC test. |
| `target-ccp-api` | Intentionally HOLD in this candidate: CCP's default observer and queue binding, quota clearance, JobSet readers still require v1beta1. A clean CRD metadata report is not client compatibility. |

The snapshot records CRD UIDs and resourceVersions but is not authenticated,
freshness-attested, or proof of API discovery, conversion-webhook health,
or object migration. Missing CRDs (including optional kinds absent from this
full pinned inventory) hold the storage check rather than silently passing.
Malformed, duplicate or paginated snapshots produce no verdict. Neither a
clean storedVersions field nor a successful synthetic fixture establishes
that migration is safe.

Remaining v1beta1 dependency audit for the pinned v0.1 delivery candidate:

- `internal/provider/kueue_reader.go`: default Workload observation still uses v1beta1; explicit v1beta2 candidate is read-only.
- `internal/provider/kueue_queue_binding.go` and
  `internal/provider/kueue_quota_cleared.go`: three v1beta1 object endpoints.
- `internal/provider/pd_jobset.go`: Workload identity query.
- `cmd/kueue-provider-smoke/{preemption,relist,journal}.go`: v1beta1 provenance.
- `scripts/kueue_*kind_smoke.sh`: manifests, raw list and recovery receipts;
  `scripts/pd_jobset_dra_kind_smoke.sh`: v1beta1 test manifests.
- Existing real-controller CI remains pinned to Kueue v0.19.6 / Kubernetes 1.34.

Before any upgrade, migrate these reader paths together, compare v1beta1 and
v1beta2 admission/release semantics on pinned real controllers, and prove
restart/reconciliation without treating an unsupported endpoint as object
deletion. Do not silently retry on another API version. Preserve original
receipt provenance. Keep production upgrade HOLD until a separately reviewed
migration, rollback and exact-head integration acceptance succeeds.

The existing disposable Kind smoke checks metadata against the installed
legacy release using its isolated admin context. It requires the legacy
reader declaration to be CLEAR and v0.21.0 compatibility to remain HOLD.
Fixture tests check legacy, migrated, v1beta2-only and invalid snapshots.

### Explicit v1beta2 single-Job observation candidate

`kueue-observe --kueue-api-version v1beta2` selects the opt-in pinned API
for the same UID-pinned Job observation. The default remains v1beta1.
Only the two exact version strings are accepted; the reader never retries the
other API on 404, denial or malformed response. The v1beta2 WorkloadList must
carry the expected group/version/kind, a nonempty resourceVersion and a complete
items array. Optional item type metadata must agree. A missing list endpoint
does not prove any Workload deletion.

The public versioned constructor exposes only a dedicated Collector wrapper,
not the complete reader with DRA, release and queue methods. The candidate records its own `kueue-v1beta2-single-pod-v1` provenance, still
unattested. It cannot perform queue binding, quota clearance or paired JobSet
admission through this version pin; those methods reject it before any read.
Existing CREATE/DELETE and recovery constructors still select v1beta1.
No production provider wiring or Allocation authority is changed.

The same legacy Kueue v0.19.6 disposable Kind smoke now requires both served API
versions to observe the same UID-pinned admitted and placed CPU Job, comparing
stable quota, identity and PodSet assignment fields (not assuming resourceVersion
stability across successive observations). This checks conversion/read parity
on v0.19.6 only, not a v0.21.0 controller or storage migration. The preflight
target remains HOLD pending full adapter and release/recovery acceptance.

### Fresh v0.21.0 target controller acceptance (not an upgrade)

The existing required Kind workflow also starts a separately named disposable
Kubernetes 1.36.4 cluster using Kind v0.33.0. The
[upstream Kind release](https://github.com/kubernetes-sigs/kind/releases/tag/v0.33.0)
node image and
[upstream Kueue v0.21.0 release](https://github.com/kubernetes-sigs/kueue/releases/tag/v0.21.0)
manifest are digest-pinned. The old Kubernetes 1.34 / Kueue v0.19.6 regression
still runs unchanged first. The new smoke requires:

- Fresh CRD storage metadata CLEAR, current v1beta1 reader HOLD, target upgrade
  HOLD, and API discovery confirming v1beta1 is absent.
- A UID-pinned CPU Job observed through the actual v1beta2 API from a
  namespace-restricted ServiceAccount, before and after Pod placement.
- The v1beta1 observer fails at the removed endpoint, without falling back.
- An independent administrator observation after test Job deletion confirms
  Workload and Pod absence and zero admitted/reserving ClusterQueue counters.
- Recreation of the same Job name rejects an observer using the old Job UID.

The candidate still exposes no v1beta2 release authority or production writer.
The deletion/recreation is a disposable test fixture operation, not a CCP
Allocation RELEASED decision. The test is a **fresh install**, not migration of
persisted v1beta1 objects, conversion-webhook recovery, or a rollback rehearsal.
It does not claim DRA/GPU allocation, capacity sharing, or physical readiness.
The target-wide preflight remains HOLD even if this smoke passes.

### Isolated v1beta2 queue binding and quota-clear candidate

The separate `KueueV1Beta2QueueCandidate` shares the existing bounded UID/RV
checks but uses only v1beta2 typed reads. Its distinct results carry the API
pin and are not accepted as release receipts by the existing reader or
reconciliation wiring. The legacy methods remain explicitly v1beta1-only.
A missing or malformed list, pagination, wrong object type, HTTP failure,
changed queue mapping or UID/RV, matching predecessor Workload, or nonzero
ClusterQueue counters yields no quota-clear observation.

The fresh-install smoke additionally runs the candidate through a separate
short-lived ServiceAccount token and CA: namespace Pod/Workload lists,
GET of the exact Job, Workload, LocalQueue and ClusterQueue names, no cross-namespace
Workload list, no other ClusterQueue GET or cluster-wide queue list, and no
write verbs. It checks the pinned binding while the CPU Job is placed,
rejects clearance while its reservation exists, compares the structural
quota-clear result after independent object disappearance, and rejects a
stale Job UID after recreation. The prior snapshot is a disposable fixture
file, not an authenticated durable receipt. The original namespace-only
observer's permissions are unchanged.

The target preflight and production release/recovery authority remain HOLD.
This is neither storage migration nor proof of per-tenant quota clearance
on an active shared queue, DRA device release, or Allocation RELEASED.

### v1beta2 composite release snapshot and controller restart

The isolated candidate also exposes `ReadReleaseSnapshot`, which joins the
historical placed Pod, Kueue quota and one DRA Claim state using the existing
two-sweep equality checks. It uses only typed v1beta2 Kueue reads and still
requires the independently authenticated historical Pod/Claim association.
A Claim GET 404 alone is not evidence; only a complete stable UID/name-absence
LIST can corroborate it. A forbidden/malformed read, identity mismatch or
resourceVersion drift fails closed for the entire composite result. The legacy
release reader remains v1beta1-only, with no fallback to the candidate.

Both API pins run the same TLS fixture regressions for live Pods, reserved
quota, allocated or deleted Claims, and cross-source drift. These fixtures
are not physical DRA or driver evidence. The disposable v0.21 CPU Kind smoke
also replaces the real Kueue controller Pod while the fixture remains live,
then requires the same Job, Workload, Pod and queue UIDs, unchanged assignment
payload, native reservation/admission, a single reserved/admitted Workload,
and a fresh forward-only structural relist fence. The fixture's prior file
and read sequence are not the production durable generation CAS. The
candidate must still reject quota clearance before the Job is deleted.

The target preflight and production release/recovery authority remain HOLD;
this does not prove a v1beta2 composite release on physical GPU hardware or
historical stored-version migration.

### Composite v1beta2 release observation: simulated DRA acceptance

The target Kind smoke additionally configures one DeviceClass-to-resource
mapping and creates a separate namespace, idle-only queue and Job using the
same digest-pinned simulated DRA example driver as the legacy gate. It requires:

- Real Kueue v1beta2 admission with logical device-count quota of one, a Ready
  Pod, its actual generated Claim reserved for that Pod UID, a matching
  simulated ResourceSlice and mock CDI injection.
- Read-only, exact-name GET plus namespace LIST permissions for the necessary
  Pod/Workload/Claim evidence; no cross-namespace lists, unrelated queue GET,
  or write access. The candidate captures the placed Job and associated Claim,
  and rejects composite clearance while they remain live.
- After fixture Job deletion, independent admin checks confirm disappearance
  of the predecessor objects and idle queue. A fresh candidate process reads
  the pinned fixture history and checks the stable three-source snapshot,
  including old Pod, Workload and Claim identities and nonempty list RVs.

The disposable history is not an authenticated durable receipt. This checks a
single logical device count, not consumable capacity, sharing, physical
isolation, NodeUnprepare attestation, generation CAS or a production hardware
release. Production upgrade, storage migration and Allocation authority
remain HOLD. A passing exact-head Kind run is required before claiming the
simulated-controller acceptance has executed successfully.

### v1beta2 consumable-capacity quota candidate

The separate capacity-only fixture publishes a synthetic 64Gi ResourceSlice
with `allowMultipleAllocations: true` and a distinct capacity mapping, using
the [v0.21 upstream configuration contract](https://github.com/kubernetes-sigs/kueue/blob/v0.21.0/site/content/en/docs/tasks/manage/setup_dra.md#set-up-capacity-based-quota-consumable-capacity).
It does NOT install a driver for that synthetic device. Every test Job has a
node selector matching no node, and the fixture checks that no Pod is placed
and no Claim is allocated.

The real controller must reserve 24Gi and 16Gi (40Gi total); a third 32Gi
request waits due to quota. A controller replacement must preserve all three
Workload UIDs, the two logical reservation payloads and the aggregate 40Gi.
After fixture deletion of the 24Gi Job, the original third Workload must be
admitted with 32Gi; the two remaining reservations must total 48Gi. The
separate short-lived read-only candidate reads exact Job/Workload/queue
identities and capacity quantities; its existing idle-queue clearance remains
rejected while the shared queue is active. No duplicate reservation is
inferred from re-reading a native reservation.

This is a real-controller logical quota exercise over synthetic capacity, not
physical sharing, memory isolation, measured usage, a durable CCP ledger,
generation CAS, or return of a CCP budget. Exact-head Kind execution is
required; the production upgrade and release authority remain HOLD.

#### Structural capacity reservation byte projection

`AdvanceKueueV1Beta2CapacityReservation` consumes the existing isolated
v1beta2 queue-binding evidence and a caller-authenticated, versioned mapping
of cluster, qualified logical resource, flavor and byte unit. It does not
assume that a resource name or suffix proves memory semantics. The candidate
retains the exact native quantity and source identities; the single PodSet's
`resourceUsage` already represents the reservation total, not per-Pod
usage to multiply again. Positive integral BinarySI/DecimalSI quantities
are converted with checked int64 arithmetic, never float rounding. Unknown
units, unsupported spellings (fractional, exponent or milli), malformed
payloads and overflow fail closed.

The result is an **absolute** reservation snapshot. A replay cannot add
bytes, and a later read with unchanged logical bytes can advance only with
the same cluster/mapping, generation, Job, Workload and queues. ResourceVersion
is opaque, and the read sequence must originate with CCP. Missing or
inconclusive reads, changed mappings or quantities, conflicting source
identity and stale observations retain the predecessor without authorizing
budget return. This narrow candidate does not implement durable storage,
concurrent CAS, quota resize, tenant budget admission or physical device
release. Callers must independently authenticate the mapping and prior
evidence; the candidate is not production-wired.

The capacity-only Kind test also applies this projection to the actual
v1beta2 reservations before and after restart, repeats a read at the same
sequence, and checks that pending and missing observations cannot return
budget. It still requires the exact-head real-controller CI to pass.

#### Durable CREATE identity correlation (read-only)

`AdvancePinnedKueueCapacityReservation` binds the structural reservation to
the exact immutable CREATE pin read through the existing context-aware
binding store. The trusted namespace and full CREATE request (including
tenant, Provider, generation, operation ID, request digest and idempotency
key) must be supplied independently of the current Kubernetes observation.
The pinned Job name and UID must match; a same-name replacement, missing pin,
database error, canceled read, mismatched request or invalid predecessor
cannot open a new reservation or return an existing charge. The read order
is bounded by PostgreSQL BIGINT range; the mapping must still be authenticated
for the Provider and cluster.

The existing Go validation workflow requires the disposable PostgreSQL test
under the restricted binding login, including reconnect, exact replay,
same-name successor rejection and closed-connection failure. This reads the
durable CREATE pin; it does NOT persist the capacity snapshot, establish
current desired generation, or perform a ledger transaction/CAS. No schema,
production grants, Allocation authority, release or quota writes are added.

#### Transactional capacity evidence candidate (not a budget writer)

The unnumbered `migrations/candidates/kueue_capacity_evidence.sql` is not
installed by the migration runner and grants no runtime privileges.
`RecordKueueCapacityEvidenceCandidate` is unmounted. The trusted caller
must supply a transaction and an independently authenticated source, mapping
and exact CREATE request. It locks current Workload, Allocation, successful
CREATE and immutable CREATE pin before reading the candidate snapshot. Only
the active generation with the exact acknowledged resource UID is accepted.
An unconfirmed CREATE or superseded/DELETE generation is inconclusive, not
zero capacity.

The candidate intentionally supports one absolute logical byte snapshot per
Allocation, not one additive row per read, mapping revision or Job name.
Foreign keys bind the source lineage. A digest over the canonical typed
snapshot protects reload consistency; the existing pinned projection
revalidates the prior and proposed values. Identical replays cause no DML.
A later conclusive read can only advance the sequence with the same charge,
mapping and identities; a sequence/digest CAS and SQL guards block charge
rewrites, nonmonotonic updates and deletion or truncation. The caller owns
commit and must roll back on error. No result can authorize budget return,
physical GPU readiness, or an Allocation state transition.

The exact-source Go CI runs the candidate inside a disposable PostgreSQL
transaction, checks first write, rollback and retry, replay, CAS, stale and
inconclusive observations, generation drift, raw mutation denial, independent
connection lock contention and schema rollback. This is not a production
writer role, durable committed restart/recovery acceptance, aggregate quota
enforcement, a physical capacity ledger or authority to release.

#### Committed capacity evidence recovery rehearsal

The exact-source CI additionally creates a fresh loopback-only PostgreSQL
database named `ccp_kueue_capacity_ci`, applies the existing numbered
migrations and commits the unnumbered candidate schema only there.
`TestKueueCapacityEvidenceCommittedRecovery` requires distinct active
backends and PostgreSQL-reported contention on the CREATE lineage. An
uncommitted snapshot is invisible to another connection; competing exact
writes commit one snapshot, with the second returning a no-op. The test
terminates the backend holding an uncommitted newer snapshot and verifies
the old committed evidence survives and the retry can advance it once.
After successful commit the caller's result is deliberately discarded and
a new connection pool replays without mutation. Stale/conflicting sequences
and UNKNOWN cannot advance or return capacity. An existing restricted
binding login must still be denied SELECT and UPDATE. CI drops the database
on exit. This models restart and pre/post-commit failure boundaries, not a
network-level lost ACK injection, database server crash or production
writer/aggregate budget authorization.

#### Scoped retained capacity evidence summary (not a quota or permit)

`ReadKueueCapacityEvidenceSummaryCandidate` is a trusted, unmounted
diagnostic read within a caller-owned transaction. A single SQL statement
reads retained evidence and the current CCP lineage for exactly one tenant
and Provider. Each row is digest-checked, compared with the immutable
CREATE pin and structurally reprojected before aggregation. Subtotals
separate the full byte mapping (cluster, revision, resource, flavor and
unit) and ClusterQueue name/UID. No cross-scope global total is reported.
The same cluster-scoped Job or Kueue Workload UID appearing twice is an
ambiguous source and rejects the entire result, even across mapping
revisions. Overflow, malformed evidence or more than 1024 rows also fails
closed without a partial result.

Evidence whose CCP lineage is no longer current is reported as an
unconfirmed subset of the retained total; it is not subtracted.
The read is not a fresh Kueue observation and does not cover workloads
without retained evidence. Empty results mean no retained rows, not
zero usage. No available-capacity value, allocation authority, budget
permit, release or production reader grant is introduced.
The rollback-only PostgreSQL test verifies tenant and Provider separation,
cluster/mapping/queue isolation, idempotent replay, retained evidence
after a superseding generation, whole-result rejection on corrupt digest,
and schema rollback. Unit tests additionally cover ambiguous source
UIDs, integer overflow and the read bound.

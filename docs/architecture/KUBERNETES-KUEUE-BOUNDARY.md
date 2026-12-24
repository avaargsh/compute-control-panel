# Kubernetes and Kueue Integration Boundary

Status: Proposed v0.2  
Date: 2026-11-02  
Decision for v0.1 POC: Kubernetes Job + Kueue built-in Job integration

## 1. Terms are not interchangeable

| Platform concept | External Kubernetes/Kueue concept |
|---|---|
| ComputeWorkload | Platform-owned compute request; not a Kueue CRD |
| Allocation | Platform-owned provider binding and evidence |
| ComputePool | Logical platform pool; not a ClusterQueue |
| QuotaBinding | Mapping from tenant/project/pool to queue references |
| Kueue Workload | Kueue-owned unit of admission |
| LocalQueue | Namespaced Kueue queue selected by a Job/workload |
| ClusterQueue | Cluster-scoped quota, cohort and fair-sharing policy |
| ResourceFlavor | Kueue description of resource/node characteristics |
| Kubernetes Job | Execution object created by the Compute Kubernetes adapter |
| Pod | Child object managed by the Job controller |
| Node binding | Decision made by Kubernetes Scheduler |

The Kueue Workload must never be called or persisted as the platform's ComputeWorkload. They have different owners, schemas and lifecycle semantics.

## 2. v0.1 integration choice

Use one path:

~~~text
Agent Runtime (direct Run capacity) OR SandboxProvider (sandbox claim capacity)
  -> Compute CP API: Create ComputeWorkload
       -> durable ComputeWorkload + ComputeOperation
            -> Compute Kubernetes adapter creates one suspended Job
                 -> Kueue built-in Job integration observes Job
                      -> Kueue creates/updates its native Workload
                           -> LocalQueue -> ClusterQueue quota/admission
                                -> Kueue admits Job
                                     -> Job controller creates Pods
                                          -> Kubernetes Scheduler binds Pods to Nodes
                                               -> kubelet / device plugins / provider run resources
~~~

The Compute Kubernetes adapter is the sole writer for the top-level Job create/delete request in this path. Kueue's built-in Job integration owns its native Workload object and admission status. The Job controller owns Pods and Job status. Kubernetes Scheduler owns Pod placement.

Compute CP reads and projects the external status; it does not write Kueue admission conditions, quota reservations, Pod bindings or controller-owned child state.

### Required implementation rules

- Create the Job in a tenant-scoped namespace with stable labels/annotations for compute_workload_id, allocation_id and desired_generation.
- Select the namespaced LocalQueue through the supported Kueue Job integration label/configuration for the deployed Kueue version. Keep the mapping in QueueBinding; do not expose raw Kueue objects as the Agent API.
- Create the Job suspended/managed according to the supported Kueue integration contract. Do not manually create a second Kueue Workload for the same Job.
- Treat the Kueue-generated Workload as an observed external resource. Record its UID/name/resourceVersion, but do not patch or delete it directly.
- Kueue admission and quota conditions are authoritative for queue admission. Pod Scheduled/NodeName is authoritative for actual node placement.
- Delete the Job through the same ComputeOperation journal. Let the Kueue integration reconcile the associated Workload and reservation; verify both resource absence and applicable quota release before marking Allocation RELEASED.

## 3. Ownership of each external object

| Object / decision | Create or decision owner | Update/status owner | Delete/cleanup owner | Compute CP behavior |
|---|---|---|---|---|
| ComputeWorkload | Compute CP API | Compute CP reconciler | Compute CP | Full domain authority |
| Kubernetes Job | Compute Kubernetes adapter | Job controller / Kueue integration for managed fields | Compute adapter requests deletion; Kubernetes controllers finalize | Own intent; observe actual status |
| Kueue Workload | Kueue Job integration | Kueue controllers | Kueue integration/controller | Read-only projection |
| LocalQueue | Cluster/platform admin or separately governed config manager | Kueue/admin | Cluster/platform admin | Reference through QueueBinding |
| ClusterQueue | Cluster/platform admin | Kueue/admin | Cluster/platform admin | Reference only in v0.1 |
| ResourceFlavor | Cluster/platform admin | Kueue/admin | Cluster/platform admin | Reference only in v0.1 |
| Pod | Kubernetes Job controller | Kubernetes controllers / kubelet | Kubernetes controllers | Read-only observation |
| Pod-to-Node binding | Kubernetes Scheduler | Kubernetes Scheduler | Kubernetes control plane | Never choose or patch NodeName |
| Device claims / device allocation | Kubernetes DRA driver and supported controllers | Kubernetes DRA/device controllers | Corresponding controllers | Capability-gated observation |

## 4. Queue and pool mapping

ComputePool is a platform grouping and policy boundary. It may map to a Kubernetes cluster plus a permitted set of LocalQueues, ClusterQueues and ResourceFlavors, but it is not a second quota ledger.

QuotaBinding maps tenant/project and workload class to:
- Kubernetes cluster/provider identity;
- namespace and LocalQueue;
- permitted ClusterQueue/ResourceFlavor domain;
- policy revision and effective time.

Kueue remains authoritative for:
- quota reservation and release;
- admission and requeue;
- borrowing, lending and fair sharing;
- preemption;
- flavor assignment;
- AdmissionChecks and topology-aware admission.

Compute CP may reject a request for platform policy reasons before submission. It must not predict or claim Kueue admission by recomputing available quota locally.

## 5. Alternative: direct Kueue Workload integration

Directly creating Kueue Workload objects is not the v0.1 path. It is only considered for a custom workload type that cannot be represented by a supported Job integration and has a dedicated Kueue integration/controller with explicit ownership of the workload-to-execution mapping.

If a future workload class uses direct Kueue Workload creation:
- it must not also use the built-in Job integration for the same logical execution;
- one controller owns creation and mutation of that Kueue Workload;
- the controller owns the mapping to the execution object;
- deletion and quota release semantics are contract-tested;
- the decision is recorded in a new ADR and compatibility matrix.

## 6. GPU, DRA and vendor integrations

GPU and DRA support is capability-gated. Compute CP describes normalized requirements and records provider observations. Kueue and the device/provider integration own actual admission and device allocation.

Do not assume every cluster supports the same:
- extended resource names;
- DRA APIs and driver versions;
- ResourceFlavor labels;
- topology constraints;
- MIG/vGPU slicing semantics;
- HAMi or vendor-specific admission behavior.

A provider capability is usable only after discovery and compatibility validation. Unsupported or unknown capabilities fail closed.

### Internal DRA NodeUnprepare receipt ingress

The standalone receipt handler is an **unmounted evidence-only boundary**, not part of the normal Compute CP API mux. When deployed as a dedicated listener, the listener must require and verify client certificates against a narrowly provisioned CA set; the handler independently rejects TLS versions below 1.3 and requires exactly one `Content-Type: application/json` header. Repeated Content-Type values are rejected before evidence resolution.

The SPIFFE workload authenticator binds the verified leaf URI SAN to the identity directory. Exact source grants constrain the principal to one cluster/source/driver/node. The restricted PostgreSQL journal separately checks the DBA-provisioned source public key, tenant/Provider/driver scope, live validity window and revocation state under a transaction-held row lock.

The signed `NodeUnprepareResources` envelope is a custom driver-adapter assertion, **not** a Kubernetes API object or gRPC response. The evidence resolver is still an injected interface; a production historical-evidence resolver and authenticated collector pipeline are not yet wired. Receipt acceptance is only immutable evidence/replay fencing. It does not prove that the driver RPC ran, that a physical device was released, that Provider liability ended, or that Allocation may become RELEASED / cost FINAL. Do not mount the listener or promote release state based on this receipt alone.

## 7. POC acceptance

The real-cluster POC must demonstrate:

1. Compute CP creates exactly one suspended Job for a ComputeWorkload generation.
2. Kueue creates exactly one corresponding native Workload through the selected Job integration.
3. With insufficient quota, the Job remains queued/suspended and no Pod is scheduled.
4. After admission, the Job is unsuspended and Pods are created; Kubernetes Scheduler selects Nodes.
5. Kueue preemption/requeue or admission rejection is reflected as an observation, not rewritten as a Compute CP scheduler decision.
6. Deleting the ComputeWorkload causes the Job and associated Kueue reservation to be cleaned up through their owners.
7. A lost create/delete ACK is recovered through ComputeOperation UNKNOWN and authoritative inspection.
8. No controller writes fields owned by another controller.

### Accepted Workload to queued Job relist fixture (CCP-15)

The disposable relist/restart smoke uses the same atomic `AcceptWorkload`
repository boundary as the staged HTTP handler. It commits Workload, PENDING
Allocation, CREATE Operation and both outbox events, then claims and starts the
operation before invoking the queued Job adapter using the durable intent.
The independent PostgreSQL test observes the committed IN_FLIGHT journal and
both events before Apply, rejects missing/draining Providers or an exact
acceptance replay, and verifies that a lost ACK stays UNKNOWN until Inspect.

The kind script requires Kueue admission, a running CPU-only pause container,
and the original pinned Job UID. A fresh process validates the relist fence,
then uses the existing inspect-only recovery worker to persist CREATE
SUCCEEDED plus one typed RESOURCE_PRESENT observation and a reconciliation
event. It independently checks the durable Workload is ACCEPTED and Allocation
is PENDING. The relist smoke then uses the atomic `AcceptWorkloadDelete`
repository boundary, advances the Workload to generation 2 and keeps the
generation-1 Allocation RELEASING. It commits the exact UID DELETE and
the causal outbox pair before claim/start/Apply. A fresh process recovers
UNKNOWN by Inspect; independent database checks require the original
Allocation to remain RELEASING even after TARGET_ABSENT, and retain the
same-name successor conflict check.
A live DELETE target must resolve to the original CREATE pin for its tenant,
workload, provider, Job name and UID; its CREATE generation and fingerprint
must still match the Job. A newer DELETE generation is allowed without
rewriting the Job's CREATE annotations; older generations and unpinned
targets are rejected. Same-generation replay remains supported for existing
fixtures and does not qualify as a newer release intent. The DRA admission smoke uses CREATE generation 7
and DELETE generation 8, including the pre-delete snapshot. TARGET_ABSENT
still does not establish physical device release or released Allocation state.
This is a fixture with a fixed queue, trusted bootstrap and separate restricted
binding login; it is not a production dispatcher, Guard Permit, application
execution or physical GPU proof, and no readiness or release state is promoted.

### Bounded batch class control-plane lifecycle (development)

Run the isolated Linux amd64 acceptance harness: `bash scripts/test-bounded-batch-envtest.sh`.
Supply `CCP_ENVTEST_DIR` containing the extracted [envtest v1.36.2 release](https://github.com/kubernetes-sigs/controller-tools/releases/tag/envtest-v1.36.2) and the `clusterqueues.yaml`, `localqueues.yaml`, `resourceflavors.yaml`, and `workloads.yaml` CRDs from the [Kueue v0.21.0 bases directory](https://github.com/kubernetes-sigs/kueue/tree/v0.21.0/config/components/crd/bases); hashes are pinned in the harness. Set absolute `CCP_GO_BIN` (Go 1.27.5), `CCP_PG_BIN` and `CCP_PG_SHARE` (PostgreSQL 16), and `CCP_BATCH_EVIDENCE` for test outputs.

The harness generates temporary loopback-only TLS and PostgreSQL state, never reads a kubeconfig or deployment credentials, applies the numbered schema, and runs the actual adapter against a restricted writer ServiceAccount and a separately scoped route observer. It also exercises the dedicated native mTLS operator acceptance and dispatch, with separate restricted directory and journal test roles, wrong Agent/subject scope denial and revocation at lease and provider-effect boundaries. It asserts the real journal's CREATE and DELETE reconciliation, safe restart and original UID fencing; zero Nodes, Pods and remaining Jobs are checked independently. By default it runs no controllers or kubelets. To run the actual Kueue v0.21.0 Job controller, core controllers and scheduler in the same disposable API, set `CCP_NATIVE_PROCESS_ONLY=1` and `CCP_KUEUE_TEST_SOURCE` to an absolute path to a clean upstream checkout at exact revision `4a96ab96c2a68a43d735d70bf75d2d7f38f47b17` (v0.21.0). The harness uses the upstream vendored module to build the test-only runner, with a dedicated test controller identity and unchanged restricted CCP account. It tests first Job admission, second submission while the first holds the sole 125m CPU quota, native process restart, cancellation of each exact UID, next admission, finished Workloads and zero ClusterQueue reservation. It does not emulate physical Pod execution, device release, production controller RBAC, or change CCP Allocation status to RELEASED. Set `CCP_KUEUE_GPU_FIXTURE=1` additionally for the actual GPU-shaped quota path: one synthetic integer extended-resource quota (`preview.ccp.example/gpu`), plentiful CPU/memory, one label-selected ResourceFlavor, exact class nodeSelector, actual Kueue quota waiting and release, and live ResourceFlavor mutation denial before claim. Real API dry-runs reject wrong model selectors and over-capacity GPU requests; the test also refuses a wrong-model Pod. This proves labeled extended-resource quota plumbing, not devices, scheduling onto a Node, CUDA/MACA, or GPU utilization. Tainted/TAS or injected-toleration Flavors are deliberately outside this preview. An actual kubelet/runtime and physical device environment are still required for those acceptance steps.

## 8. Official references

- Kueue concepts: https://kueue.sigs.k8s.io/docs/concepts/
- Kueue admission: https://kueue.sigs.k8s.io/docs/concepts/admission/
- Kueue Workload: https://kueue.sigs.k8s.io/docs/concepts/workload/
- Kueue run workloads: https://kueue.sigs.k8s.io/docs/tasks/run/
- Kubernetes Jobs: https://kubernetes.io/docs/concepts/workloads/controllers/job/
- Kubernetes scheduler: https://kubernetes.io/docs/concepts/scheduling-eviction/kube-scheduler/

Pin the Kueue and Kubernetes compatibility matrix per deployment. These links describe the upstream concepts; they do not imply that a cluster integration has been tested.

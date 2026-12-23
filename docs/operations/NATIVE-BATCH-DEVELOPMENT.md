# Native CCP batch developer preview

This explicitly selected loopback service is separate from the default
read-only metadata listener. It does not act on Agent Runtime or Sandbox
Claim requests. One deployment binds one dedicated operator, tenant, project,
registered provider, pool, immutable task class and Kueue namespace/route.
Kueue remains the scheduler. This preview does not attest physical GPU
assignment or Allocation RELEASED.

## 1. Prepare an isolated environment

Build using the repository toolchain and apply the numbered PostgreSQL
migrations through the normal migrate command. Run it on an isolated
PostgreSQL 16+ database before the service. The service never runs migrations,
provisions identities, grants permissions, creates a queue, or installs an
admission policy.

The repeatable Linux amd64 acceptance harness is
`bash scripts/test-bounded-batch-envtest.sh`; see the source checkout’s docs/architecture/KUBERNETES-KUEUE-BOUNDARY.md for
its verified test assets. It starts only disposable, loopback-bound
PostgreSQL and Kubernetes API servers. No kubelet or physical node is started. By default the harness runs no Kueue
manager; its optional real-controller mode is documented in the source checkout. After verifying and extracting the revision-addressed
candidate bundle, run the same harness from the matching source checkout
with CCP_NATIVE_PROCESS_ONLY=1 and CCP_NATIVE_EXTRACTED_BINARY set to the
absolute path of its extracted bin/compute-control-panel. The harness
rechecks the reported candidate version and runs that binary rather than
recompiling it.

Provision separate DB logins: directory (SELECT-only on the two identity
tables), journal (Workload/Operation/Allocation/Outbox/observation access
and required metadata row-lock columns), and the existing attested
`ccp_kueue_job_binding` role. The fixture's exact local grants are in
`scripts/native-batch-process-fixture.sh`. Do not use a superuser or give the
journal role permission to change identity/project grants, provider state,
or outbox payloads. Each DSN is a separate bounded file and the three
connections must point to the same database endpoint; use TLS verify-full
except for disposable loopback tests. Do not copy fixture trust-mode settings
to a shared database.

Provision a dedicated namespace, workload ServiceAccount (without API
permissions), Kubernetes Job writer (create/get/delete Job, list relevant
Workloads and Pods), and independent route/admission reader (named GETs
only). Ensure the namespace's Pod Security admission level is restricted.
The configured native operator must have a dedicated mTLS workload
identity in `/ns/compute-control-panel/sa/` and current explicit project
grant from the directory. Agent Runtime/Sandbox identities cannot use it.

## 2. Configure the one immutable class

Set `CCP_NATIVE_BATCH_CONFIG_FILE` to a private absolute JSON file. The
following is a **template**: replace the route UIDs and file paths with
independently verified values. The JSON uses the provider class's Go field
names within the three typed objects.

```json
{
  "listen_address": "127.0.0.1:8443",
  "database": "ccp",
  "journal_login": "ccp_native_journal",
  "journal_dsn_file": "/run/ccp/journal.dsn",
  "directory_login": "ccp_native_directory",
  "directory_dsn_file": "/run/ccp/directory.dsn",
  "binding_dsn_file": "/run/ccp/binding.dsn",
  "trust_domain": "cluster.local",
  "server_cert_file": "/run/ccp/server.crt",
  "server_key_file": "/run/ccp/server.key",
  "client_ca_file": "/run/ccp/operator-ca.crt",
  "api_url": "https://127.0.0.1:6443",
  "api_ca_file": "/run/ccp/kube-ca.crt",
  "route_token_file": "/run/ccp/route.token",
  "writer_token_file": "/run/ccp/writer.token",
  "grant": {
    "Subject": "spiffe://cluster.local/ns/compute-control-panel/sa/native-operator",
    "TenantID": "tenant-a", "ProjectID": "project-a",
    "ProviderID": "provider-a", "PoolID": "pool-a",
    "CapabilityDigest": ""
  },
  "class": {
    "TenantID": "tenant-a", "ProjectID": "project-a",
    "ProviderID": "provider-a", "PoolID": "pool-a",
    "ClassID": "cpu-batch", "ClassRevision": "v1",
    "Image": "registry.example.invalid/approved-image@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
    "ServiceAccount": "batch-task",
    "MaxCPUMilli": 1000, "MaxMemoryBytes": 536870912,
    "MaxAccelerators": 0, "MaxDurationSeconds": 120,
    "Route": {
      "ClusterNamespaceUID": "replace-kube-system-uid",
      "Namespace": "native-batch", "NamespaceUID": "replace-namespace-uid",
      "LocalQueueName": "local", "LocalQueueUID": "replace-localqueue-uid",
      "ClusterQueueName": "cluster", "ClusterQueueUID": "replace-clusterqueue-uid",
      "FlavorName": "flavor", "FlavorUID": "replace-resourceflavor-uid"
    }
  },
  "admission": {
    "Writer": "system:serviceaccount:native-batch:writer",
    "KueueController": "system:serviceaccount:kueue-system:kueue-controller-manager",
    "JobController": "system:serviceaccount:kube-system:job-controller"
  }
}
```

The image digest must be an actual, independently approved image that can
execute without root, privileged access or a ServiceAccount token. The
template deliberately does not specify a runnable image. A CPU-only class
omits Accelerator; an accelerator class supplies one explicitly verified
vendor/model/resourceName mapping and a positive maximum. Use
`compute-control-panel --native-batch-class-digest` to get the immutable
capability digest and set that digest in both the grant and administrative
Provider registration. It is not an availability or GPU claim.

For a label-selected GPU pool, set `FlavorNodeLabels` in the class to the
exact independently provisioned `ResourceFlavor.spec.nodeLabels` (for
example in the disposable test: `{"preview.ccp.example/gpu-model":"a100"}`).
The class digest binds these labels alongside the image, resource mapping,
queue UID and service identity. CCP submits the exact nodeSelector; Kueue
matches the one pinned Flavor. The live observer compares placement before
claim/effect, and Job and Pod admission enforce the complete selector.
An unexpected label, changed Flavor content, taints, injected tolerations,
or topology-aware scheduling Flavor is not supported by this bounded
preview and is rejected. Do not remove these controls to accommodate an
unsupported Flavor. Verify the actual device-plugin resource and operator
labels before configuring a real accelerator; the synthetic namespace
used in the test does not correspond to physical GPUs.

Upgrading an existing development namespace to a new admission contract
requires re-rendering the exact policies under the administrator's
authorization and independently applying them before service start.
The service intentionally refuses to start with stale policy rules.

Render the required policy and binding objects without cluster access:

```sh
compute-control-panel --render-native-batch-admission > native-admission.json
```

An administrator must review/install them into the dedicated pinned
namespace and grant the route reader named GET access to those four objects.
The policy is default-deny for that namespace's Job/Pod creation,
class/resource ceilings, approved image, writer/controller identities,
single container, and isolation; the independent route read pins the
namespace and Queue/Flavor UIDs. Only the configured Kueue controller may
change Job suspension. Use real Pod Security restricted admission as well.
The service reads back the exact policy/binding specs, refuses missing
objects or observed CEL warnings, and issues bounded positive and negative
**server dry-runs** before readiness. No real Job is created by startup.
See [Kubernetes ValidatingAdmissionPolicy](https://kubernetes.io/docs/reference/access-authn-authz/validating-admission-policy/)
and [Kubernetes CEL](https://kubernetes.io/docs/reference/using-api/cel/).
The isolated actual Kueue controller fixture covers quota admission and release; actual Pod/root runtime and physical device acceptance remain separate before claiming product readiness beyond this developer preview.

## 3. Start and operate

```sh
compute-control-panel --serve-native-batch
```

The server deliberately binds to loopback, uses verified mTLS, and runs a
bounded native-only journal sweep. The default invocation remains read-only.
Startup validates the DB endpoint/roles, migration receipt, class
registration, route, and live admission. If configuration/authority is
absent it fails closed. Driver errors and credential paths are not logged.
The operator can submit with a stable Idempotency-Key through the existing
API:

```sh
curl --cacert /path/operator-ca.crt --cert /path/operator.crt --key /path/operator.key \
  -H 'Content-Type: application/json' -H 'Idempotency-Key: task-1' \
  --data '{"api_version":"compute.platform/v1","project_id":"project-a","owner_ref":{"service":"compute-control-panel","resource_type":"batch-task","resource_id":"task-1"},"resources":{"cpu":"0.25","memory":"128Mi"}}' \
  https://127.0.0.1:8443/api/v1/workloads
```

Use the returned workload_id and status_url; GET with the same mTLS identity
to inspect the operation and allocation phases and the native-only
`native_observation` object:
- `WAITING_FOR_QUOTA`, `KUEUE_ADMISSION_PENDING`, `KUEUE_ADMITTED_PENDING_START`, `KUEUE_ADMITTED`, `POD_PLACED`, `POD_RUNNING` and `JOB_SUSPENDED` are bounded live observations. `POD_RUNNING` requires the exact re-read Pod to report Kubernetes phase Running; it is not an application health or device-assignment claim.
- `JOB_SUCCEEDED` / `JOB_FAILED` reflect native Kubernetes Job terminal conditions; `KUEUE_EVICTED` reports native eviction/preemption. None attests device allocation.
- `CREATE_UNCONFIRMED`, `DELETE_UNCONFIRMED`, `JOB_DELETION_CONFIRMED` come from the durable journal, not live quota release. `UNKNOWN` means no current trustworthy observation.
- Read errors, stale identity or version, or inconsistent owner/UID/queue/quantity are never promoted to readiness. The identity and journal snapshot are checked again after bounded HTTPS observation. A revoked identity/grant is denied; no stale observation is disclosed.

For cancellation, issue
DELETE to the status URL with a *different*, stable Idempotency-Key. Native
authorization is rechecked at claim/start and immediately before actual
provider mutation. Missing admission before claim leaves CREATE PENDING;
expired/in-flight/UNKNOWN operations are inspected, never blindly rerun.
SIGTERM closes readiness, drains the listener and stops the sweep. Restarting
the same configured process reconstructs accepted history and durable UID
pins/tombstones from PostgreSQL.

Operation SUCCEEDED means the provider-side Job object was verified (or
the exact DELETE target was absent), not that a Pod ran successfully. Do
not reinterpret Allocation PENDING/RELEASING as GPU allocated or released.

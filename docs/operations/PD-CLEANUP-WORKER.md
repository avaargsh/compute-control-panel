# PD cleanup worker (candidate operation)

The standalone `ccp-pd-cleanup` command consumes already committed, canonical
PD cleanup events for **one** operator-selected tenant, Owner, Provider, Pool
and namespaced JobSet. It is not a general Workload DELETE dispatcher, HTTP
service, or cleanup acceptance authority. It never activates a JobSet or
marks an Allocation released, a device unprepared, or cost final.

## Build and provision

Use the repository-pinned Go toolchain (`GOTOOLCHAIN=local`):
```sh
make build
bin/ccp-pd-cleanup --version
```
The executable is source-built; the existing five-binary unsigned release
candidate archive is unchanged. This is not a production release. In a reviewed
source checkout, see `charts/ccp-pd-cleanup/README.md` and
`docs/operations/PD-CLEANUP-CANDIDATE.md` for verification and installation.
For the downloaded candidate, start with `README.md` in the downloaded candidate directory;
after verifying and extracting the accompanying `cleanup-chart.tgz`, see
`ccp-pd-cleanup/README.md` inside the extraction directory. The chart does not
provision database credentials or change the candidate release archive.

Before starting the process, an independent operator/DBA must:

- Apply the normal migrations, then independently review/provision the
  candidate roles and policies in `migrations/candidates/delete_worker_role.sql`
  and `migrations/candidates/pd_cleanup_worker_role.sql` on PostgreSQL 16+.
  Provision the exact journal login mapping through the DBA-controlled
  binding table. Never grant the worker the DBA/acceptance identity.
- Provision a separate restricted UID-binding PostgreSQL login using the
  existing binding-role migration and verifier. Use the same durable pin and
  tombstone database as the canonical CREATE. The worker must not be given
  staging or acceptance credentials.
- Provision a dedicated Kubernetes ServiceAccount in the configured namespace:
  Role verbs **get, delete** on `jobsets.jobset.x-k8s.io` restricted by
  `resourceNames` to the exact JobSet. No CREATE, PATCH, UPDATE, LIST, WATCH,
  DELETECOLLECTION, wildcard resources or cluster-wide grants. Mount the
  rotating token and API CA. Verify these privileges separately; the command
  validates TLS/token configuration locally, not the RBAC grants.
- Mount config and secrets read-only, readable only by the service account or
  dedicated OS user. PostgreSQL DSN files contain the explicit connection
  strings (use authenticated TLS for remote production databases). Use separate
  files; no DSN or token in argv, JSON or service environment. Rotation of
  PostgreSQL credentials requires restart; the Kubernetes token is reread on
  each API request.

## Run

All fields are required. Substitute the actual operator-provisioned identities
and paths; do not copy the example into a live environment as-is.

```json
{
  "tenant_id": "example-tenant",
  "project_id": "example-project",
  "owner_service": "example-owner-service",
  "owner_resource_type": "workload",
  "owner_resource_id": "example-workload",
  "provider_id": "example-provider",
  "pool_id": "example-pool",
  "worker_id": "example-cleanup-instance",
  "namespace": "example-ns",
  "jobset_name": "example-jobset",
  "local_queue": "example-queue",
  "resource_claim_template_name": "example-claim",
  "api_url": "https://kubernetes.default.svc",
  "ca_file": "/var/run/ccp/ca.crt",
  "token_file": "/var/run/ccp/token",
  "journal_dsn_file": "/var/run/ccp/journal.dsn",
  "binding_dsn_file": "/var/run/ccp/binding.dsn",
  "lease_ttl": "10s",
  "sweep_interval": "1s"
}
```

```sh
bin/ccp-pd-cleanup --config /etc/ccp/pd-cleanup.json
```

The lease TTL must be 5s–5m; the polling interval must be at least 100ms and
no longer than the lease. No listener is opened. Startup fails closed for
missing/malformed configuration, credential files or either database role
attestation. It does not automatically install migrations or issue tokens.

Structured stdout events: `pd_cleanup_worker_started` (both database roles
attested), `pd_cleanup_event` (event ID and observed operation state),
`pd_cleanup_scan_failed`, `pd_cleanup_event_failed`, and
`pd_cleanup_worker_stopped`. Error logs are intentionally sanitized; investigate
database/Kubernetes health through independently authorized operator channels.
SIGTERM/SIGINT cancel the bounded scan and close the owned database pool.
The next process re-scans durable events after lease expiry; ACK is not
absence evidence. No broker-delivery dependency or in-memory fallback exists.

The exact source-built image and Helm Deployment are exercised by the disposable Kind/PG16
acceptance: mismatched scope rejection, real DELETE, SIGKILL after durable ACK,
lease expiry, a fresh Pod recovering via Inspect, and SIGTERM shutdown.
The negative scope bootstrap also exercises the standalone host command;
actual runtime exit codes 137 and 0, name-scoped RBAC, install/scale/upgrade/
uninstall, and externally provisioned Secret preservation are required.
This tests the simulated controller/API boundary, not physical GPU operation
or hostile-worker-proof observation authenticity.

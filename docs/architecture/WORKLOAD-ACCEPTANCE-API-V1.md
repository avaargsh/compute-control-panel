# Workload Acceptance API v1

## Scope

This document describes the dependency-injected HTTP acceptance boundary for creating, reading and requesting deletion of a Compute Workload. The handlers implement `POST /api/v1/workloads` and `GET`/`DELETE /api/v1/workloads/{workload_id}` for `compute.platform/v1`. It is a staged application component; it is not mounted by the service's default `main` entry point.

The CREATE handler's only write path is `Repository.AcceptWorkload`, which atomically persists the Workload, initial Allocation identity, CREATE Operation, and the two dispatchable Outbox events.

## Request contract

- Exactly one `Idempotency-Key` header is required; maximum length is 256 bytes.
- The request body is capped at 1 MiB.
- Unknown fields, malformed JSON, duplicate object keys, trailing JSON values and invalid field combinations are rejected.
- Exactly one of `compute_profile_ref` or `resources` is required.
- `project_id` and `owner_ref` are part of the normalized request intent.
- Tenant ID, caller service identity, Provider ID, Pool ID and provider-native resource identity are never accepted from the request body.

## Trust and authorization boundary

1. **Authentication** — the injected `WorkloadAuthenticator` must validate the caller's service credential and return a trusted principal containing Tenant, Subject, Service and allowed Project IDs.
2. **Scope** — the handler checks that the requested Project belongs to the principal's project grants and that `owner_ref.service` matches the authenticated service. The initial owner mapping is intentionally allowlisted (`agent-runtime/run` and `sandbox-provider/sandbox-claim`).
3. **Authorization** — the injected `WorkloadCreateAuthorizer` must enforce the service policy and any required Guard Permit. It receives the fully decoded request and normalized request digest. It runs before idempotency lookup and before Provider resolution, so rejected callers cannot use Provider selection as a capacity oracle.
4. **Idempotency replay** — the repository is queried by Tenant + Idempotency-Key and the full immutable request identity. An exact replay returns the original Workload, Allocation, Operation and event identities without asking the Provider selector to make a new decision. Reusing the key with a different digest or immutable owner/project/profile identity returns a conflict.
5. **Provider resolution** — only a new authorized request invokes the injected `WorkloadProviderSelector`. Provider and Pool identities are selected server-side.
6. **Atomic acceptance** — `AcceptWorkload` commits the Workload, initial `PENDING` Allocation, bound CREATE Operation and both Outbox events in one PostgreSQL transaction. The operation request digest binds the Workload request intent; the selected Provider remains a durable fact on the Operation and Allocation rather than being part of the replay identity. Concurrent first submissions with the same key converge on the same durable acceptance. A new acceptance requires a row in `public.compute_providers` in the `REGISTERED` state, held with a shared lock through commit. A missing registration or concurrent Drain yields HTTP 503 `NO_ELIGIBLE_PROVIDER` and rolls back all acceptance writes. Exact replay precedes this fence; registration is necessary but does not prove READY or capacity eligibility.

## Initial response semantics

A successful new acceptance or exact replay returns HTTP `202 Accepted` with:

- `workload_id` and `desired_generation`
- `desired_state` and `observed_phase`
- `allocation_id` and `allocation_phase`
- `compute_operation_id`

Acceptance means the control plane durably recorded the intent. The initial Allocation phase is `PENDING`. It does not prove Kueue admission, Pod placement, DRA device ownership, Provider execution or capacity readiness.

The create response includes a relative `Location` and `status_url` pointing to the authenticated `GET /api/v1/workloads/{workload_id}` route. The composed `NewWorkloadAPIHandler` registers create, read and delete handlers together.

## Authenticated Workload read

`GET /api/v1/workloads/{workload_id}` requires the same authenticated service principal. The repository first scopes the lookup by the principal's Tenant ID and reads Workload, Allocation history and ComputeOperation history from one read-only Repeatable Read snapshot. The handler then checks the Project grant and injected Read authorizer before returning the projection.

A missing Workload, another Tenant's Workload or a Workload outside the caller's Project grants all return the same 404 response. A Read-authorizer rejection returns a generic 403. Responses use `Cache-Control: no-store` and omit Tenant ID, request digest, provider resource UID, lease owner, fencing token and raw internal error details. Allocation/Operation IDs and statuses are exposed as scoped control-plane history. Each history collection is bounded to the latest 100 entries in chronological order; `history_truncated=true` signals that older entries exist and are omitted from this v1 response.

The handler intentionally does not claim Provider readiness or Kueue/DRA admission; status fields reflect only the persisted Workload, Allocation and Operation records.

## Authenticated Workload deletion

`DELETE /api/v1/workloads/{workload_id}` accepts the same verified service credential and a single stable `Idempotency-Key`. The body is optional, capped at 16 KiB, and allows only the optional CREATE-shaped `authorization` object. The caller cannot choose Tenant, Project, owner, generation, Provider, Allocation, resource name or UID.

The repository resolves the durable Workload scope and latest historical Allocation/unique successful CREATE in one Repeatable Read snapshot. A missing or out-of-scope Workload returns 404. The authenticated service must match the stored owner mapping and hold the Project grant. The injected Delete authorizer receives a server-assembled intent and canonical SHA-256 request digest, and must enforce owner policy and any required Guard Permit on every attempt, including exact replays. The canonical JSON fields, in order, are `api_version`, `tenant_id`, `project_id`, `owner_ref`, `workload_id`, `desired_generation` and `operation_kind` (DELETE). Authorization proof is excluded from the digest and durable payloads. Denied authorization returns 403; an unresolved or conflicting CREATE returns 409.

The provider-operation digest separately binds this request digest, DELETE generation/kind, source CREATE operation ID, Provider ID and exact target resource name and UID. The DELETE idempotency namespace is distinct from CREATE. `AcceptWorkloadDelete` locks and rechecks Project/owner, historical CREATE, generation and exact resource target before any write, including scope on replay. The transaction advances the desired generation, keeps the historical Allocation at its CREATE generation, marks the Workload and Allocation RELEASING, and records one pending DELETE plus two causally linked Outbox events. No provider call occurs in the handler; a draining Provider remains eligible for teardown.

A successful new acceptance or exact authorized replay returns 202, `Location`, `workload_id`, `desired_generation`, `desired_state=DELETE_REQUESTED`, `compute_operation_id` and `status_url`. The receipt does not claim release; GET exposes persisted progress. A separate authoritative absence and applicable reservation/device release fence must establish final release. This route remains unmounted by default.

### DELETE execution boundary

The staged `DeleteDispatcher.Dispatch` takes only a trusted tenant scope and the committed operation-pending event ID as its wake-up reference. It resolves the event, its exact causal Workload delete event, historical successful CREATE, and UID-bound operation from PostgreSQL; a broker payload is never mutation authority. Low-level operation-recorded events and reserved PD operations are not eligible. Both lease Claim and Start recheck the committed acceptance and current RELEASING Workload/historical Allocation under the operation CAS and generation fence. The configured adapter must match the durable Provider registry fingerprint; a DRAINING Provider is eligible for teardown.

Only a committed IN_FLIGHT lease allows Apply. A successful, lost, or mismatched provider ACK leaves UNKNOWN (or an expiring lease if persistence fails). Redelivery of a non-PENDING operation does not Apply again. The existing recovery worker performs Inspect with a new fence; authoritative TARGET_ABSENT may complete the DELETE Operation but cannot commit resource RELEASED. Any subsequent PENDING retry requires the repository's existing inspect-confirmed no-effect transition. The disposable real-kind relist smoke invokes `ReconcileEvent` for initial Apply and starts the same dispatcher's periodic sweep in the fresh inspect-only recovery process.

Broker publication ACK is independent of Operation completion. The staged `SweepPage` enumerates tenant-scoped, committed acceptance event IDs with a bounded keyset page (at most 100), regardless of Outbox delivery state. It selects PENDING, UNKNOWN, and leases expired by the PostgreSQL clock; every candidate is resolved and fenced again by `ReconcileEvent`. PENDING goes through Dispatch; UNKNOWN and expired execution leases go through Inspect, never direct re-Apply. The scanner isolates per-event failures. The staged `RunSweep` starts immediately with a fixed trusted tenant/owner and a mandatory result reporter, runs one bounded page at a time with a timeout no greater than the operation lease TTL, advances the cursor past handled events and rewinds at the end of a pass. Query failures retain the cursor; every page (including failures and empty pages) is followed by a delay. Context cancellation stops scheduling, and a new process safely begins from the start of the durable journal. An Inbox acknowledgement is not an atomic transaction with provider effects. A production authenticated broker subscription, supervised worker wiring and policy remain deployment gates; the default service is unchanged.

The isolated `migrations/candidates/delete_worker_role.sql` candidate introduces a restricted NOLOGIN group and DBA-owned scope keyed by the authenticated login's PostgreSQL OID and name. Its RLS denies unbound/cross-tenant access independently of caller parameters, permits row locks but not Workload or Allocation updates, restricts operation updates to nonterminal ordinary accepted DELETEs, and only permits provider inspection and reconciled-event inserts. The Provider registry is read-only and tenant-associated; neither acceptance events, ACKs, device/release evidence nor authority tables are writable. Existing non-worker ACL semantics are preserved. This is a trusted worker credential: Go still enforces CAS, exact acceptance and observed-provider semantics, not an arbitrary SQL client's trustworthiness. The role and policies are verified in a separately migrated disposable database; they are not installed by the default migration runner. The disposable kind relist proof runs acceptance separately from the UID-fenced DELETE executor and its fresh Inspect-only sweep; the latter two receive the tenant-scoped worker login and the separate binding login, never the acceptance DSN. The independent fixture audits the causal event pair, TARGET_ABSENT evidence and unchanged RELEASING projection. Independent provisioning review, runtime credential custody and production rollout are still required.

## SPIFFE/mTLS service identity adapter

`SPIFFEWorkloadAuthenticator` accepts requests only when `request.TLS` contains a peer certificate and a verified chain whose leaf matches the peer leaf. It requires exactly one SPIFFE URI SAN under the configured trust domain, then resolves that identity through `WorkloadIdentityResolver` to Tenant, Service and Project grants. The resolver's returned Subject must exactly equal the certificate SPIFFE ID.

The HTTP server must be configured with `tls.Config.ClientAuth = tls.RequireAndVerifyClientCert` and a narrowly scoped trusted Client CA bundle. The adapter deliberately does not parse Tenant or Project claims from URI path segments. Trust-domain provisioning, certificate rotation, resolver storage and production TLS wiring remain deployment responsibilities.

## Dependency interfaces and rollout

The handler constructor rejects missing authentication, authorization, Provider-selection or repository dependencies. ID generation defaults to cryptographically random identifiers.

No concrete service-token authenticator, project/Guard authorizer or production Provider selector is wired yet. The handler must remain unmounted until those implementations are integrated and independently tested. The default service entry point continues to expose only health and metadata endpoints.

## Verification

The PR test suite covers unauthenticated requests, Project scope denial, owner/service mismatch, duplicate JSON keys, client-selected Provider rejection, authorization-before-provider ordering, idempotency conflict, replay before Provider resolution, server-side Provider selection, and binding of the CREATE Operation to the initial Allocation. SPIFFE tests cover verified-chain requirements, exact trust-domain/URI identity, ambiguous IDs and resolver subject binding. Read tests cover Tenant/Project isolation, read authorization, history projection, response redaction and create→Location→GET. PostgreSQL integration tests cover durable lookup, tenant-scoped read snapshots, changed Provider selection on replay, concurrent replay and stable event identity.

Production rollout remains gated on real Provider Inspect/authentication, broker/outbox worker durability, tenant AuthN/AuthZ and RLS, and Kueue/DRA/Pod evidence.

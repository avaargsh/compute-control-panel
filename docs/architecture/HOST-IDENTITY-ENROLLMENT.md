# HostIdentity PostgreSQL enrollment boundary

Status: **unmounted authenticated-ingress candidate**. Immutable HostIdentity bindings and durable session-epoch/heartbeat receipts exist in PostgreSQL. The dedicated host-only X.509 verifier, revocable subject-grant boundary and standalone session/heartbeat HTTP handler are implemented in PR #197; issuer-CRL enforcement is added in PR #203; atomic in-process CRL snapshot rotation is added in PR #204. The handler remains unmounted. No independent hardware attestation, administrator enrollment workflow, OCSP, automated CRL distribution, Kubernetes Lease ingestion, hardware trust, or GPU capacity authority is enabled.

## Authority and lifecycle

- CCP Provider Registry remains the sole writer and authority for Provider registration, cluster scope and Drain.
- Kubernetes remains authoritative for Node identity and Lease observations.
- HostIdentity binding stores an immutable tuple: Host ID, Provider ID, cluster scope, native Node UID and authenticated subject reference.
- A changed Node UID or subject requires a new binding and explicit supersession/quarantine; it is never an in-place adoption.
- A binding receipt timestamp is assigned by PostgreSQL after the Provider row lock. It is not a heartbeat or proof of a live host.

## PostgreSQL 16 least-privilege boundary

Migration `0022_host_identity_bindings.sql` requires a separately provisioned role before applying migrations:

```sql
CREATE ROLE ccp_host_identity_guard_owner
    NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE
    NOREPLICATION NOBYPASSRLS;
```

The migration rejects unexpected ownership, membership, direct grants, default privileges or CREATE authority. It then grants this role only:

- `USAGE` on schema `public`.
- `SELECT(provider_id, cluster_scope, state)` on `public.compute_providers`.
- `UPDATE(provider_id)` on `public.compute_providers`.

PostgreSQL 16 requires UPDATE privilege on at least one column to execute `SELECT ... FOR SHARE`. The grant is deliberately limited to the immutable key column; the guard function never updates Provider state. The role is NOLOGIN, NOINHERIT, has no runtime members, and owns only the fixed-search-path `SECURITY DEFINER` trigger function. The function rejects invocation from any relation other than the permanent HostIdentity binding table, and EXECUTE is revoked from PUBLIC and the migration user; only the NOLOGIN guard owner retains it.

The migration temporarily grants schema CREATE only to transfer function ownership, then revokes it before commit. A non-superuser migrator must have the normal, separately approved ownership-transfer authority for this dedicated role. Never grant this role to an application or host-enrollment login.

A HostIdentity enrollment writer needs only `USAGE` on `public` and `INSERT` on `compute_host_identity_bindings`; it receives no Provider SELECT/UPDATE, no direct trigger-function execution, and no binding UPDATE/DELETE/TRUNCATE. The guard itself reads and locks the Provider row under its restricted owner.

## Durable session epoch and heartbeat receipt boundary

Migration `0023_host_session_fencing.sql` requires two independently provisioned roles before migration:

```sql
CREATE ROLE ccp_host_session_guard_owner
    NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE
    NOREPLICATION NOBYPASSRLS;

CREATE ROLE ccp_host_session_writer
    LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE
    NOREPLICATION NOBYPASSRLS;
```

The migration fails closed if either role has unrelated ownership, memberships, default privileges, direct grants or CREATE authority. The non-login guard owner receives only Provider identity/scope/state SELECT plus UPDATE(provider_id) for the PostgreSQL `FOR SHARE` lock, and HostIdentity binding SELECT plus UPDATE(host_id) for `FOR UPDATE`. It owns the two append-only session tables and fixed-search-path SECURITY DEFINER functions. Any temporary migration-role membership used for ownership transfer is revoked before commit.

The dedicated session writer receives schema USAGE and EXECUTE only on `compute_host_session_start_authenticated` and `compute_host_session_heartbeat_authenticated`. Migration `0024_host_session_subject_grants.sql` revokes its EXECUTE on the raw tuple-based functions. It receives no direct Provider, binding, session, heartbeat, subject-grant or audit-table privileges. Do not grant this role to a host or tenant principal; it is an internal ingress-service credential.

Session start is one database statement. The caller supplies a stable `RequestID` and must persist it before the first attempt, then reuse it for every retry of that same intent. PostgreSQL serializes the global request key with a transaction-scoped advisory lock and a unique constraint. An exact request replay returns the original server-issued session ID and timestamps (including after a later Provider Drain); reusing the key with a changed binding, expected epoch or TTL is rejected. A different request ID still goes through Epoch CAS and cannot replace an active predecessor.

1. Lock the Provider row `FOR SHARE` and require exact `REGISTERED` state/scope.
2. Lock the immutable HostIdentity binding row `FOR UPDATE` and require exact Host/Provider/cluster/Node UID/subject.
3. Lock the latest durable session epoch, require the caller's expected epoch, and reject replacement while its predecessor remains unexpired.
4. Generate the opaque session ID in PostgreSQL and record issued/expiry timestamps from `clock_timestamp()` after lock acquisition.

TTL is bounded to 1 second through 24 hours. Epoch 0 is valid only when no session history exists; a new session after expiry advances exactly one epoch. Provider Drain and session start serialize on the Provider row.

The session table intentionally has no foreign key to the binding table: session start validates and locks the exact immutable binding before insert, while the binding's own BEFORE TRUNCATE guard remains the authoritative rejection path (a PostgreSQL FK would reject TRUNCATE earlier with a different SQLSTATE). Heartbeat receipts use the same Provider → binding → latest-session lock order. The latest epoch, session ID, immutable binding, Provider REGISTERED state, DB-clock expiry, strictly increasing sequence and SHA-256 digest are checked in the same function. An exact sequence/digest replay returns the original receipt timestamp without inserting another row or extending expiry. A stale sequence, conflicting digest, foreign binding, old epoch, expired session or DRAINING Provider is rejected. Session and heartbeat history is append-only; all mutation and TRUNCATE triggers are ENABLE ALWAYS.

The raw tuple-based database entrypoints are internal persistence primitives, not host authentication. Production ingress must call only the authenticated wrappers. Migration 0024 adds an immutable DBA-provisioned subject grant, a one-way DB-timestamped revocation field, append-only grant audit, and a fixed-search-path SECURITY DEFINER wrapper that resolves the subject to the exact immutable binding. The writer cannot read or mutate the grant table or invoke the raw functions.

## Implemented authenticated host ingress candidate (PR #197; not mounted)

The transport identity is a **dedicated machine certificate**, not a workload/Console service-account identity. The standalone handler in `internal/httpapi/host_session_ingress.go` uses the host-only verifier in `internal/hostidentity/credential.go`; it does not call the workload SPIFFE authenticator or accept a tenant, service, subject, HostID, ProviderID, cluster scope or Node UID from request JSON.

### Host certificate profile and proof of possession

- The dedicated host trust bundle and trust domain are explicit handler dependencies. The serving listener must independently set `tls.RequireAndVerifyClientCert`, use the same host-only ClientCAs bundle, enforce TLS 1.3 or later, and never share workload/Console trust roots.
- The HTTP handler independently requires TLS 1.3 or later, a TLS peer certificate and a non-empty `VerifiedChains` entry whose leaf matches the peer leaf. It then independently verifies the presented DER chain against the dedicated host roots.
- The leaf must be valid at the verifier's current clock, non-CA, carry `KeyUsageDigitalSignature`, explicitly include `ExtKeyUsageClientAuth`, and must not use `ExtKeyUsageAny`.
- The original SAN extension must contain exactly one URI GeneralName and no other SAN identity. The URI must be canonical `spiffe://<trust-domain>/host/<machine-id>`; workload namespace paths, aliases, extra SANs, foreign trust domains, malformed chains and expired certificates fail closed.
- TLS client authentication proves possession of the certificate's private key. It does **not** prove TPM/TEE state, secure boot, image integrity, physical device ownership or Kubernetes Node truth. Those facts still require an independent machine-attestation authority before an operator provisions a subject grant.
- The unmounted verifier requires an explicit, bounded issuer-CRL bundle. Every non-root certificate in every verified path must have exactly one current CRL signed by its actual issuer, with matching Authority Key Identifier, issuer `cRLSign` usage, valid signature and current `ThisUpdate` / `NextUpdate` window. Missing, malformed, duplicate-issuer, expired, not-yet-valid, wrong-key, unsupported delta/indirect or serial-revoking CRLs fail closed before repository access.
- CRLs are parsed into an immutable `HostCredentialRevocationListStore` snapshot together with the exact configured issuer certificates. A caller that already holds a trusted, pre-fetched CRL bundle may call `Replace` to publish a complete new snapshot atomically without restarting the handler. Before publication, every CRL must be current, cover exactly the configured issuer set, match issuer DN and AKI, and verify under an issuer CA with `cRLSign` usage. Replacement also rejects CRL-number or `ThisUpdate` rollback, refuses to remove any previously revoked serial, and accepts an equal CRL number only for byte-identical DER. Invalid updates leave the last known-good snapshot in place. The issuer set is immutable for the lifetime of a store; CA issuer changes require a separately reviewed trust-bundle rotation and store reconstruction. CRL-number, ThisUpdate and revoked-serial monotonicity are **in-process only**: the store has no durable rollback ledger, so a process restart establishes a fresh baseline from the provisioned bundle and cannot detect rollback relative to the previous process. The startup provisioning path must therefore supply the latest independently verified CRLs; deployments requiring durable rollback detection must remain unmounted until that authority is implemented. The store does not fetch distribution points, schedule refreshes, authenticate a CRL source, or implement OCSP; each request still verifies revocation against the actual presented certificate path and revoked serial before repository access. The update caller must therefore be a trusted configuration/control-plane component, not a host request or public endpoint. A request that loaded the previous snapshot before replacement may finish; deployments requiring quiescent revocation must drain in-flight ingress requests before acknowledging the rotation. Operational deployments requiring automated distribution or OCSP must remain unmounted until those policies are implemented and reviewed.
- Current software authorization revocation remains the one-way HostIdentity subject-grant revocation below. Emergency CA distrust still requires host trust-bundle rotation. CRL verification is not a complete PKI operations system.

### Subject grant and atomic authorization

Migration `0024_host_session_subject_grants.sql` creates `compute_host_identity_subject_grants` and its append-only audit table.

- A DBA/operator provisions a grant only after independent enrollment approval. The row binds one dedicated host URI subject (whose canonical machine-id must equal the immutable internal HostID under migration 0024) to one immutable HostID/Provider/cluster/native Node UID tuple and records the owning tenant. Subject is a primary key and HostID is unique, so one host certificate cannot silently become a shared identity for multiple hosts, nor can one HostID be silently rebound to another subject.
- Grants are not created by the host endpoint. Runtime writer credentials cannot SELECT/INSERT/UPDATE/DELETE/TRUNCATE grants or read the audit table. The grant owner remains a separate administrative boundary.
- Revocation is a one-way `revoked_at` / reason update. A trigger assigns the database timestamp and appends an audit event with `session_user`; grants and audit history cannot be deleted or truncated.
- The authenticated SQL wrappers accept only the verified certificate subject. They resolve the exact grant and fixed `compute-host-agent` service in PostgreSQL; tenant/service are not caller-supplied parameters. They acquire a transaction-scoped shared advisory lock keyed by subject. The revocation trigger acquires the matching exclusive lock, so an in-flight start/heartbeat commits before revocation, while a request queued behind revocation observes the revoked grant.
- Session start and heartbeat recheck the grant window after the raw Provider/binding/session operation returns. If the grant expires while waiting on row locks, the wrapper raises SQLSTATE `28000`; the transaction rolls back the tentative session/receipt. Requested session expiry may not exceed the grant expiry.
- The writer can execute only the authenticated wrappers. Raw tuple-based session start/heartbeat functions remain owned by the NOLOGIN guard role and are not executable by the writer.

Provisioning is an administrative operation, not an API. Example shape (replace all placeholders only from independently approved enrollment evidence):

```sql
INSERT INTO public.compute_host_identity_subject_grants
    (subject, tenant_id, service_name, host_id, provider_id, cluster_scope, node_uid, expires_at)
VALUES
    ('spiffe://ccp.example/host/<internal-host-id>', '<tenant-id>', 'compute-host-agent',
     '<internal-host-id>', '<provider-id>', '<cluster-scope>', '<native-node-uid>', '<authorization-expiry>');
```

Revoke a subject once; the trigger supplies the authoritative timestamp and appends the audit row:

```sql
UPDATE public.compute_host_identity_subject_grants
   SET revoked_at=pg_catalog.clock_timestamp(),
       revocation_reason='CREDENTIAL_REVOKED'
 WHERE subject='spiffe://ccp.example/host/<host-id>'
   AND revoked_at IS NULL;
```

The grant trigger rejects every other update, DELETE and TRUNCATE. Re-authorization requires a separately reviewed new grant/binding workflow; never clear `revoked_at`.

### Standalone HTTP contract

The handler registers routes only on a private mux returned by `NewHostSessionIngressHandler`; it is not mounted by `cmd/compute-control-panel/main.go`.

| Operation | Request | Server-owned behavior |
| --- | --- | --- |
| `POST /internal/v1/hosts/session/start` | `Idempotency-Key`, `expected_epoch`, `ttl_seconds` | Resolve certificate subject grant; create/replay durable epoch and DB-clock receipt |
| `POST /internal/v1/hosts/session/heartbeat` | `epoch`, `session_id`, `sequence`, `agent_version` | Resolve certificate subject grant; compute canonical SHA-256 digest server-side; persist ACCEPT/REPLAY receipt |

- JSON bodies are size-bounded, require one `application/json` Content-Type, reject duplicate keys, nulls, unknown/case-aliased fields and trailing data.
- The subject is extracted only from the verified certificate URI SAN. No identity or binding fields are accepted from JSON or forwarding headers.
- Heartbeat digest is computed over the canonical typed request with a versioned domain separator. The host cannot provide its own digest, wall clock, Node UID, health, device UUID or GPU readiness claim.
- The handler maps authorization denial to 403, stale/conflicting session fences to 409, malformed input to 400 and repository failure to 503 without leaking SQL details. It returns no-store responses.
- A real mTLS test proves the client certificate's private-key possession and host URI profile; a missing client certificate fails at the TLS handshake, while a workload URI signed by the same CA is rejected by the host profile verifier.

### Pre-mount acceptance matrix

| Case | Required outcome |
| --- | --- |
| No mTLS, wrong host CA, expired certificate, workload URI, ambiguous/non-canonical SAN | Reject before repository call |
| Certificate URI subject has no exact grant, maps to the wrong immutable binding, or has a revoked/expired grant | Reject; no session/heartbeat row |
| Same subject mapped to another HostID or another subject mapped to an existing HostID | Database uniqueness/FK/check rejection |
| Grant revocation races session start/heartbeat | Shared/exclusive subject lock gives one clear order; requests after revocation reject |
| Grant expires while waiting on Provider/binding locks | Postflight DB-clock check rejects and rolls back tentative rows |
| Requested session TTL exceeds grant expiry | Reject; no durable session row |
| Drain races with session start/heartbeat | Existing Provider row lock and session fence reject new effect |
| Lost start ACK / exact heartbeat replay | Original session/receipt only; heartbeat replay does not extend expiry |
| Certificate serial revoked, missing or expired issuer CRL | Reject before repository access; exact issuer signature, AKI, freshness and serial are checked on every request |
| CRL update malformed, stale, regressing, missing an issuer, or removing a revoked serial | Reject replacement and retain last known-good snapshot; expired snapshots still reject every host request |
| CRL distribution source unavailable or OCSP response required | No fetcher, scheduler or OCSP client exists; keep listener unmounted if automated distribution/OCSP is mandatory |
| Missing TPM/TEE/Node Lease/device evidence | No hardware trust, GPU READY/free/released or capacity assertion |

This is an internal software identity and durable session boundary only. It does not add an enrollment API, hardware attestation, OCSP validation or automated CRL refresh/distribution, Kubernetes Lease freshness, physical GPU UUID evidence, health, DRA release, G04/G05 or Cost FINAL. Keep the handler unmounted until the independent machine authority, operational grant provisioning, CRL refresh/OCSP operating requirements, dedicated listener configuration, independent security review, exact-head CI and branch governance are separately approved.

## Session verification

The exact-source PostgreSQL 16 acceptance suite proves first epoch issuance, database-generated ID/time, active predecessor rejection after repository restart, expiry-gated epoch increment, concurrent first-start single-winner CAS, Provider Drain rejection, heartbeat monotonicity, exact replay idempotency, conflict rejection, unchanged session expiry, function-only restricted LOGIN access, immutable history and SECURITY DEFINER/ACL catalog boundaries. CI requires these tests to run without SKIP.

The exact-source Go validation also requires the standalone HostSession HTTP
handler to pass `TestHostSessionIngressRestrictedPostgresLifecycle` without
SKIP. This disposable end-to-end test uses actual TLS 1.3 with ephemeral
dedicated CA, CRL and client certificate, two independently provisioned
tenant/Provider/Node tuples, and the distinct execute-only
`ccp_host_session_writer` LOGIN. The HTTP response is matched to the exact
persisted immutable binding, session ID/epoch, original database receipt time
and server-computed canonical heartbeat digest. Restarting the test listener
and opening a new SQL connection, start and heartbeat replays return the
original durable fence/receipt without additional rows; changed intent and
cross-host reuse reject. An unregistered subject or workload certificate is
denied; after committed grant revocation both replay and new writes reject
and the original audit/rows remain intact while the other tenant is
unaffected. This closes the software mTLS-to-PostgreSQL path only; the test
does not mount a production ingress, provision an independent machine
authority, attest a physical Node/GPU, attach GPU readings to a heartbeat,
or certify CRL distribution/rollback across restarts.

## HostIdentity binding verification

The disposable PostgreSQL 16 acceptance test uses a real, distinct LOGIN with only HostIdentity INSERT. It proves:

- Enrollment succeeds for an exact REGISTERED Provider without Provider SELECT/UPDATE.
- The login cannot read or mutate Provider, change/delete/truncate a binding, execute the guard function directly, or assume the guard owner.
- A concurrent Provider Drain holding the row lock blocks enrollment; after Drain commits, enrollment fails with SQLSTATE `23514` and persists no binding.
- The guard function is SECURITY DEFINER, owned by the dedicated NOLOGIN role, has `search_path=pg_catalog, pg_temp`, no PUBLIC EXECUTE, and exactly the required Provider column privileges.
- All three immutable/insert/truncate triggers are ENABLE ALWAYS.

These are database-boundary tests only. Production enrollment still requires independently authenticated host attestation, authorization, revocation, durable session issuance/CAS and operational credential provisioning before any listener is mounted.


## Read-only heartbeat freshness projection (#182)

The pure `hostidentity.AssessHeartbeatFreshness` projection consumes an independently resolved immutable binding, the latest durable session/receipt and database-authoritative time. No receipt means UNKNOWN, even if the session was recently issued. FRESH expires at the earlier of the receipt timestamp plus configured heartbeat maximum age and the absolute session expiry; the boundary is exclusive. A mismatched binding, invalid digest, malformed session or backward clock is UNKNOWN. A valid old receipt is STALE. Exact replay never changes the durable timestamp, so it cannot refresh this projection.

The unmounted internal PostgreSQL query `readHostHeartbeatFreshness` now reads an exact tenant/binding, active subject grant, REGISTERED Provider, latest epoch and latest receipt in that epoch, using one statement snapshot and PostgreSQL statement time inside a read-only transaction. It returns no session ID, digest or credentials. Its caller must independently authorize the binding and use a dedicated reader; the existing restricted session writer cannot execute the query. No reader role or deployment grant is introduced here. Do not use a DBA connection for runtime or treat the point-in-time result as a commit fence. A subsequent restricted entrypoint must provide the role boundary, correlate Kubernetes Node UID/Lease observations and recheck authorization. FRESH here is not physical GPU health, allocation eligibility, a release decision, or metering authority. Missing/stale evidence must not release an existing allocation. No new persistence store or API is introduced.


## Joint host liveness evidence (unmounted)

`hostidentity.CorrelateHostLiveness` requires exact tenant, host, provider, cluster and Node UID on both durable heartbeat and Kubernetes Lease observations. `kubeinventory.Reader.ObserveBoundNodeLease` reuses the existing authenticated Node/Lease double-read and caps the returned Lease evidence by the collection's original TTL. It requires an independently authorized binding and exact configured cluster scope; no automatic scope aliases are permitted. The reader must be provisioned for the intended Provider by trusted deployment configuration, not inferred from Node metadata. Both sources must remain fresh at evaluation, with a separate maximum observation age; joint validity ends at the earliest source/cache expiry. Future observations fail closed. Clock alignment is a deployment prerequisite, not inferred from this predicate. No source may substitute for the other. The result is only corroborated liveness, not scheduling eligibility, physical GPU health or allocation release. The unmounted internal `Repository.observeHostLiveness` now connects the durable reader and bound Node Lease reader using a trusted route. `ObserveHostLiveness` brackets the Kubernetes read with two independently authorized database snapshots, requires matching immutable epoch/receipt sequence, receipt time and expiry, rejects clock rollback or a Lease outside the observation bracket, and bounds the entire collection to at most 30 seconds. This is conservative point-in-time corroboration: it is not a cross-system transaction, a cryptographic receipt attestation, or a protected-effect permit. The PostgreSQL integration regression uses a synthetic Lease callback; the actual Kubernetes L2 source test is a separate gate. No production read role or serving endpoint is wired.

The internal observation carries the receipt sequence from the existing append-only `(host_id, epoch, sequence)` primary key. Equal timestamps alone do not identify a receipt. Regression coverage rejects a changed sequence even with unchanged timestamp/expiry, and inserts an actual successor receipt during the PostgreSQL orchestration test's synthetic Lease callback. The response still contains no session ID or receipt digest.


## Execute-only Observer candidate acceptance

The prior exact source `1c869034da6e4996f70a806824133936a2c0b872` passed Go, real kind inventory L2, Kueue kind and Draft evidence checks. The next candidate replaces the privileged reader in the joint test with `observeRestrictedHostLiveness`, calling only the sanitized snapshot function via a separate SQL connection. The disposable inventory CI service applies `migrations/candidates/host_observer.sql` in one transaction, then enables a fixture-only LOGIN on the observer role. The test checks session_user/current_user, denies raw table access and writer execution, checks receipt identity after closing/reopening the connection, rejects foreign tenant scope, executes real Kubernetes RBAC and denies after committed revocation including after reconnect. The test does not establish an independently authenticated tenant principal at the database boundary: a trusted service must authorize each scope. No production LOGIN is supplied by candidate SQL. The formal migration and deployment catalog/credential policy remain blocked by the pending migration lineage. Do not run the joint fixture on a production database; no physical GPU evidence.

### Observer role promotion prerequisite

The candidate DDL may reuse a clean, pre-existing cluster-wide `ccp_host_observer` NOLOGIN role for another database. It rejects LOGIN, unsafe attributes, role memberships in either direction, unrelated ownership, default ACL ownership, schema/database CREATE, replication-role parameter authority, raw public relation/column access and sequence privileges. This is a candidate migration hardening step, not a numbered migration or deployment login. The transaction-scoped PostgreSQL role preflight regression covers clean reuse and unsafe-role rejection; fresh/upgrade multi-database migration rehearsal and migration-lineage enforcement remain separate gates. Do not enable the fixture LOGIN in a deployed database.

### Restart checkpoint validation (unmounted)

`NewHostCredentialRevocationListStoreFromCheckpoint` validates a current signed CRL bundle against an independently authenticated last-committed bundle for the same issuer set. An expired historical checkpoint can constrain monotonicity but cannot authorize a live request. Missing, malformed, incorrectly signed or future checkpoints, decreasing CRL numbers or ThisUpdate, changed bytes at the same number, and removal of revoked serials fail closed. Exact current replay is permitted. The constructor does not establish checkpoint provenance, provide durable storage, prevent rollback of an entire checkpoint, or atomically publish a new checkpoint. No runtime listener uses it. A separately trusted durable CAS authority and fail-closed startup/refresh wiring remain required before deployment.

### Checkpoint publication contract (unmounted)

The authority API binds a positive revision to a domain-separated SHA-256 digest of length-framed, issuer-ordered exact DER. Publication loads the trusted committed checkpoint, validates both its digest and the incoming signed bundle against retained revocations and monotonicity, and requires confirmed compare-and-swap of revision and digest. Missing state, stale expected anchor, invalid bytes, conflict, and ambiguous commit fail closed. Exact replay is read-only; it does not assert that a later concurrent update cannot occur. The supplied test authority is in-memory only. Production requires independent rollback-resistant trust, durable transactional storage, explicit provisioning and startup/refresh fencing. No listener is mounted and no automatic bootstrap is allowed.

### PostgreSQL CRL checkpoint authority candidate (unmounted)

`migrations/candidates/host_crl_authority.sql` defines a singleton, explicitly provisioned checkpoint with SHA-256 payload integrity and revision+digest CAS through fixed-search-path SECURITY DEFINER functions. A dedicated trusted publisher is execute-only in this schema; the candidate creates NOLOGIN roles and no checkpoint. The adapter encodes the same canonical length-framed DER bytes as the existing digest and requires a confirmed transaction with `synchronous_commit=on`. The real disposable PostgreSQL regression uses an independent fixture LOGIN and two connections. This protects ordinary concurrent publication and transaction rollback, not whole-database rollback or hostile DBA. Only the trusted publication service may access the publisher credential: the SQL function does not verify CRL signatures or monotonic revocations. Candidate roles are not yet reusable across databases; formal role provisioning, catalog preflight, separate trusted monotonic anchor, crash recovery, and runtime refresh remain deployment prerequisites. No listener is mounted.

### Independently pinned runtime checkpoint (unmounted)

The dedicated NOLOGIN `ccp_host_crl_reader` role may execute only the checkpoint load function, not CAS, owner-role escalation or raw table access in the CRL schema. `HostCRLReader` implements a read-only Go interface. `LoadHostRevocationCheckpointStore` requires an independently trusted expected revision and digest, validates the actual committed DER and current issuer signatures, and denies a stale or restored database snapshot even if its CRL is validly signed. The real PostgreSQL test simulates an administrator restoring a prior valid row while the trusted expected anchor remains at the latest revision. This does not establish an external anchor source, protect rollback of that source, or fence requests against later updates. A separate trusted anchor provider and refresh policy remain mandatory. No runtime listener is mounted.

### Challenge-bound independent signed anchor (unmounted)

The startup loader can request a fresh 32-byte cryptographic challenge from an independent signed-anchor source, then verify Ed25519 with an independently provisioned public key and deployment scope. The domain-separated, length-framed statement binds the scope, challenge, revision and digest. Only the matching current signed CRL checkpoint can initialize the store. Replay of a captured proof, wrong key or scope, altered revision, unavailable signer and an older database checkpoint fail closed. The source must honor cancellation and read its own latest committed anchor; signing is only a primitive, not an independent durable authority. A rolled-back or compromised signer can still sign stale state. No signer endpoint, key provisioning, durable external monotonic storage, runtime refresh fence or production listener is provided.

### Independent authority signer and two-cluster rehearsal (unmounted)

`HostRevocationAnchorSigner` binds a trusted checkpoint reader, copied Ed25519 key, exact deployment scope, immutable issuer set and trusted clock. It signs only the actual persisted current checkpoint after canonical digest and issuer signature validation. Its API accepts scope and nonce, never a caller-selected anchor. The mandatory disposable test reuses the existing candidate PostgreSQL CAS schema in a second service with different credentials and verifies distinct PostgreSQL system identifiers. The independent authority is advanced first; a stale primary is denied until explicit catch-up, then a fresh signature allows startup. Reconnecting and reconstructing the signer must preserve the committed revision. This is a two-cluster CI rehearsal under one runner, not production administrative isolation, protection against rollback of the independent authority, a distributed atomic transaction, network signing endpoint or automated recovery. No listener is mounted.

### Bounded reconciliation after partial CRL publication (unmounted)

`ReconcileHostRevocationCheckpoint` reads the independently authenticated expected committed checkpoint, validates its current signed canonical bundle, and permits primary catch-up only across exactly one revision with retained revocations and monotonic CRL numbers. The authority is read-only; missing state, same-revision disagreement, primary ahead, skipped revisions, rollback, CAS conflict and unconfirmed commit fail closed. Exact replay is read-only. Both stores are reread after commit; success is a point-in-time observation, not distributed atomicity or a runtime readiness guarantee. On ambiguous outcomes reload both stores, never roll back the independent authority. The two-cluster rehearsal exercises actual recovery after authority-first publication. No automatic multi-version repair, network service or production listener is mounted.

### Isolated HostSession listener lifecycle (unmounted candidate)

`NewHostSessionListener` owns a caller-provisioned server certificate/key and exclusive initially unready CRL Runtime. It constructs a dedicated TLS 1.3 listener with required verified client certificates from the same host trust roots as ingress. It does not accept an arbitrary TLS configuration or static CRL fallback. `Serve` takes an already bound plain listener, supervises the refresh loop, gates business ingress on running/current readiness, and closes admission before cancellation and bounded HTTP drain. Separate operator `HealthHandler` reports only status codes and must be mounted on an independently authorized management surface; it is not exposed on the host listener. The lifecycle test uses loopback TLS and a repository fixture; earlier real PostgreSQL ingress tests remain mandatory. No command, production port, deployment credential, numbered migration, process-wide health endpoint, distributed transaction fence or production release is provided.

### Explicit host service configuration assembly (unmounted)

`NewHostSessionService` assembles the dedicated Listener and Runtime from a bounded, explicit self-signed host CA issuer bundle, pinned independent Ed25519 public key, scope and trust domain, explicit refresh/freshness/shutdown budgets and injected read-only checkpoint, signed-anchor and business repository dependencies. No default CA, static fallback, authority private key or publisher adapter is accepted. This direct-root candidate does not implement intermediate CA chains, credential file loading, network signing, DB login proof, bind configuration or production process startup. Caller must provision and verify actual independent services and restricted identities before mounting. Construction alone is unready.

### Linux host credential directory (unmounted candidate)

The optional directory loader uses a dedicated absolute operator-provisioned path and fixed names: host-ca.pem, anchor-public.pem, tls-cert.pem and tls-key.pem. Inline material is mutually exclusive. Descriptor-relative opens reject final symlinks, hardlinks, nonregular files and unsafe ownership or write permissions; private key access is owner-only. Bounded reads check descriptor metadata again before handing material to the existing composition root. No credential contents or absolute credential paths are included in loader errors. Ancestor paths, mount namespace and privileged operator remain trusted; multiple files are not an atomic rotation snapshot. Symlink-based projected Kubernetes secrets and automatic rotation are intentionally unsupported. No production command or bind configuration is supplied.

### Independent anchor HTTPS transport (unmounted candidate)

The fixed-scope anchor handler accepts a single 32-byte nonzero challenge from a verified TLS 1.3 client with an explicitly pinned leaf certificate. It signs only its own committed checkpoint via the existing signer. The read-only HTTPS source uses dedicated server roots and client identity, a fixed origin, no redirects or proxy, bounded time and response size. The fixed binary proof contains revision, digest and Ed25519 signature; Runtime still verifies the exact challenge, scope and pinned signing key. Repeated challenge requests are read-only and not a server-side nonce ledger; replayed proofs for a fresh challenge fail Runtime verification. The caller must provision a separate mTLS listener, certificate lifecycle and independently secured authority persistence. No production network listener, key provisioning or process isolation is claimed.

### Network-backed dual PostgreSQL acceptance candidate

A separate test mode connects the managed HostSession Listener to the real fixed-scope HTTPS anchor handler over loopback mTLS. The signer reads the independently committed restricted PostgreSQL checkpoint; the Runtime receives only its public key and the HTTPS source. The test disables successful anchor responses (HTTP 503) without changing either database, requires fail-closed admission on the existing HostSession connection, restores successful responses and requires automatic recovery with unchanged durable receipt. It then repeats the independently advanced anchor, primary catch-up, revoked leaf denial, replacement credential replay and shutdown checks. This is a disposable test of network transport and two real databases in one test process, not independent deployed processes or a physical network partition.

### Restricted database login startup preflight (unmounted candidate)

The checked PostgreSQL constructors validate a live dedicated connection, require the exact session and effective role, deny elevated attributes, role membership, schema creation and replication-mode changes, and inspect effective EXECUTE and protected table/column privileges without invoking mutation functions. Reader and publisher roles are separate, and the HostSession writer requires authenticated wrappers rather than raw tuple functions. The disposable integration harness uses these constructors and rejects administrative or mismatched logins. This is a bounded startup observation, not a complete database audit or a per-transaction ACL fence; the caller must own the pools and independently ensure reconnects, grants, DDL and credential provisioning preserve the restriction. No production credentials or grants are changed.

### Dedicated anchor listener lifecycle (unmounted candidate)

The dedicated anchor listener constructs its own TLS 1.3 policy with explicitly provisioned client roots and pinned leaf, exposes only the challenge handler on its signing port, and uses bounded read, write, idle and shutdown budgets. Cancellation closes admission and cancels request contexts before HTTP drain. A separate local liveness handler is not mounted on the authority port and does not assert database readiness. The single-use listener does not bind a production socket, provision keys, start a separate process or demonstrate independent deployment.

The lifecycle test also blocks a checkpoint read with a signing timeout longer than the shutdown budget. It requires explicit shutdown to cancel that read, deny the proof and complete the bounded drain rather than waiting for the ordinary signing timeout.

### Independent Authority composition root (unmounted candidate)

The Authority composition root accepts only a checkpoint-authority capability, a dedicated Ed25519 signing key, a distinct host-issuer bundle and the dedicated mTLS listener identity. It rejects read-only adapters at the type boundary, missing publisher dependencies, mismatched scopes, missing client pinning, invalid lifecycle budgets, malformed PKCS#8 keys and reuse of an Ed25519 host-CA key. It does not open PostgreSQL, bind a socket, provision credentials or start a process; the caller remains responsible for checked publisher-login construction and the Serve lifecycle.

### Independent Authority credential directory (unmounted Linux candidate)

The Linux loader reads a fixed six-file layout: host issuer CA, Ed25519 signing key, TLS server certificate/key, client CA bundle and pinned client leaf SHA-256. It rejects inline credential material, relative or symlinked final directories, unsafe directory/file permissions, symlinks, hardlinks, FIFOs, malformed roots and invalid leaf digests. Private key buffers are cleared after composition. Ancestor path and mount namespace integrity remain operator trust boundaries; this loader is not a live secret-rotation mechanism and does not start a process or bind a socket.

### Standalone Authority process (unmounted Linux candidate)

The `cmd/host-anchor` process opens the dedicated PostgreSQL publisher DSN, requires `sslmode=verify-full` with an absolute CA file, verifies the actual `ccp_host_crl_publisher` login and effective ACL through the checked adapter, then loads the six-file protected credential directory before binding sockets. The signing listener requires an explicit IP address; the separate liveness listener is loopback-only and uses a different TCP port. SIGINT/SIGTERM cancels signing requests, drains the Authority listener and closes the health listener within bounded deadlines. No DSN or private key is logged.

Required environment: `CCP_HOST_ANCHOR_DATABASE_URL`, `CCP_HOST_ANCHOR_CREDENTIAL_DIR`, `CCP_HOST_ANCHOR_SCOPE`, `CCP_HOST_ANCHOR_LISTEN_ADDR`, and `CCP_HOST_ANCHOR_HEALTH_ADDR`. This is a standalone executable candidate; independent deployed-process, container, Helm, real network partition and production database acceptance remain outstanding.

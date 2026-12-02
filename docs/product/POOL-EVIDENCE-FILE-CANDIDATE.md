# Pool evidence file — candidate deployment input

Status: Draft. Linux local file adapter, not a mounted API or a collector.
Use the existing independently authorized inventory, alias, health and
occupancy signing functions. No test keys or test fixture publisher is a
production collection mechanism.

The adapter accepts one configured clean absolute path per fixed
InventoryPoolBinding. Provision a local directory controlled by the deployment
administrator; no untrusted user may modify any parent directory. The service
needs only read access. A separately authorized publisher writes a complete
snapshot to a temporary regular file in that directory and atomically renames
it over the configured path. Do not write in place. Use a local filesystem;
network/FUSE read deadlines are not guaranteed by context cancellation.

Transport v1: exact Go json.Marshal(pd.InventoryPoolEvidence) bytes, optionally
followed by one LF, up to 8 MiB including LF. The adapter rejects unexpected,
duplicate, missing or case-variant fields, wrong scope/revisions, nonregular
files and symlink leaves. A missing or unreadable file fails closed; no cached
snapshot is used. This byte format is not a new signature scheme. The existing
signed payload verification and independent signer/host authority bracket
are still mandatory. A signed older snapshot can be accepted only within the
current authority and freshness window; this is not a durable anti-replay
watermark, atomic revocation or physical capacity proof.

## Deployment credential preflight (candidate)

Use two distinct restricted PostgreSQL login connections: the identity
directory login has SELECT on the two service identity/project grant tables
only, while the Pool grant login executes the restricted Pool authority
functions and has no raw table access. Neither is an administrator login.
Before constructing a handler, call `postgres.CheckPoolReadDeployment`
with both trusted expected login names and the host-route requirement.
The check denies missing directory reads, directory writes and grant options,
access to other public relations, Pool-owner functions and role memberships
on the identity login. The Pool reader must have no effective raw access to
any public relation (including unrelated audit tables, newly created tables,
views, column grants, and sequences). Direct, inherited and PUBLIC grants
are checked before the API can be constructed, even on the no-host-route
candidate. The required authority tables and functions must also exist.

This is a point-in-time catalog check, not per-connection authentication,
database-instance identity proof or a complete DBA audit. Pin both DSNs
independently to the intended database, do not log them, and recheck on
credential, schema or role changes. The route remains unmounted.

### Check an isolated candidate database

After building the matching checkout with `make build`, provision the
candidate schema and restricted roles in an isolated database using the
reviewed DBA procedure. This command checks already-provisioned credentials;
it never creates roles, applies migrations, binds an HTTP listener or queries
GPU hardware. It is not an installer and does not enable the Pool route.

Set separate, operator-controlled regular DSN files (absolute paths, up to
8192 bytes each) with PostgreSQL URLs specifying the expected login and
database, and an explicit TLS mode. Use `sslmode=verify-full` for nonlocal
databases; `sslmode=disable` is accepted only with literal 127.0.0.1 for
disposable local testing. Both URLs must specify the same endpoint. Do not
put passwords in command-line arguments or logs.

```bash
export CCP_POOL_IDENTITY_DSN_FILE=/run/secrets/ccp-pool-identity.dsn
export CCP_POOL_READER_DSN_FILE=/run/secrets/ccp-pool-reader.dsn
export CCP_POOL_IDENTITY_LOGIN=ccp_pool_identity
export CCP_POOL_READER_LOGIN=ccp_pool_reader
export CCP_POOL_DATABASE=ccp
export CCP_POOL_HOST_ROUTES=required
bin/compute-control-panel --check-pool-database
```

Set `CCP_POOL_HOST_ROUTES=not-required` only for the explicitly limited
no-host-coverage candidate. An exit status of 0 and the
`pool_database_preflight=PASS` marker mean the named database and the
selected credential catalog checks passed. A nonzero exit never falls back
to listening or an administrator connection. The same endpoint name is
not an independent cluster identity check; a PASS is not API or physical
capacity acceptance.

Next deployment step: bind this reader to the existing
ComputePoolReadDependencies.ReadEvidence callback with an independently pinned
PoolHostAuthorityResolver. Keep the route unmounted until deployment role
preflight, real collection, exact cluster identity and installation tests pass.

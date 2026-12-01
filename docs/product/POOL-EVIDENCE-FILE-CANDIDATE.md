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

Next deployment step: bind this reader to the existing
ComputePoolReadDependencies.ReadEvidence callback with an independently pinned
PoolHostAuthorityResolver. Keep the route unmounted until deployment role
preflight, real collection, exact cluster identity and installation tests pass.

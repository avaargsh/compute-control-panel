# DRA historical source trust — acceptance contract

Status: proposed acceptance contract for #33 / #244, not a deployed authority.

The durable resolver is deliberately unmounted. The pre-delete snapshot and queue
history are immutable structural records. A SHA-256 digest, a database grant, a
Source label, an API resourceVersion, or a signed driver receipt alone is not
collector attestation. Do not provision VerifyHistory as a no-op or infer trust
from those fields. Do not retroactively sign existing unverified history.

## Required independent evidence

| Evidence | Required authority and binding |
| --- | --- |
| Pre-delete snapshot and Kueue queue history | Authenticated collector, exact tenant/provider/cluster/namespace, original CREATE and DELETE identity, snapshot and queue content, observation time, independently provisioned collector authorization; captured before DELETE intent |
| Provider absence | Authenticated provider observation source with exact tenant/provider/operation/generation/target UID, observation and event IDs, reconciliation version, observation content and time; independently tied to the committed journal |
| Kubernetes live observations | Route-pinned cluster, trusted CA and service identity, read-only permissions, exact historical UID/RV fences; no untrusted endpoint or credentials from the receipt |
| Driver receipt | Existing separately authorized SPIFFE identity and registered signing key, current revocation and database-clock freshness; not a substitute for the above |

Reuse existing authenticated source infrastructure wherever it supports these
requirements. If it cannot authenticate an historical source, leave that
source unsupported and return unavailable. The signed driver identity must
not gain write permission to the historical collector or Provider journal.
Do not add a second release-state writer.

## Before mounting the resolver

- Implement an independently provisioned history verifier; specify collector
  identity, key or credential lifecycle, authenticated write/attestation
  boundary, source authorization and revocation semantics. A caller-supplied
  function that returns nil is not sufficient production evidence.
- Prove positive end-to-end resolver integration using real PostgreSQL
  histories and authenticated Kubernetes observation transport in an isolated
  environment; verify absence records through the actual reconciliation path.
- Deny absent, expired or revoked source grants; foreign tenant/provider/cluster/
  namespace; changed snapshot, queue or observation content; replay across
  operation/generation/UID; tampered observation/outbox links; and missing
  collector provenance. Verify no journal write on rejection.
- Prove database and collector errors fail closed; ensure independent source
  authorization is rechecked at the appropriate recording boundary, not only
  once at resolver construction. Verify exact replay and restart behavior.
- No physical GPU, NodeUnprepare execution, Allocation RELEASED or Cost FINAL
  claim from simulated Kind or CPU-only fixtures. Existing locked release
  commit fence and independent journal verification remain mandatory.

Separate source-verification implementation and exact-source joint CI are
open acceptance tasks. Independent security review and #166 remain gates.

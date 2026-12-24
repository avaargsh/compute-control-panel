# Troubleshooting local install and run

This pre-release guide is for a private local Demo, an extracted Linux
candidate or a scoped Live Console. Passing these checks does not establish
physical GPU readiness, production authorization, or scheduling capacity.
Start with the [agent quickstart](AGENT-QUICKSTART.md) and
[CLI reference](CLI-REFERENCE.md). Work on the instance that you own; do not
stop unrelated processes, overwrite archives, or change production RBAC.

## Local startup

### Missing or incompatible Go

#### Symptom

```text
GO_NOT_FOUND
GO_VERSION_TOO_OLD
GO_VERSION_UNKNOWN
```

#### Cause

The source path requires the Go version declared in `go.mod`; the Makefile
uses the installed SDK and does not automatically download another.

#### Fix

Run `bash scripts/doctor.sh --json` from the trusted checkout. Select the SDK
pinned by [Go validation](../../.github/workflows/go.yml). Missing Go does not
prevent running a verified native Linux candidate; use the matching
[candidate](CANDIDATE-BUNDLE.md) or [React preview](REACT-PREVIEW-BUNDLE.md) guide.

### Default loopback port unavailable

#### Symptom

```text
PORT_IN_USE
PORT_UNKNOWN
```

#### Cause

The default Demo address is already occupied or the probe cannot establish
its state. An unknown probe is not evidence that the port is free.

#### Fix

For a verified installed Demo, choose an OS-assigned loopback port:

```bash
bin/ccp-demo -addr 127.0.0.1:0
```

For a verified React archive, use:

```bash
bin/ccp-demo -addr 127.0.0.1:0 -ui-react
```

Use the exact printed loopback URL and retain the process ID that you
started. Do not kill the previous listener. If ownership is ambiguous or the
actual bind fails, report it rather than trying to free an arbitrary port.

### Candidate checksum, source identity, or extraction failure

#### Symptom

```text
react_preview_verify=FAIL
```

#### Cause

Wrong source, digest, file set, or a destination collision blocks extraction.
A checksum from the same untrusted archive is not independent authorization.

#### Fix

Follow the [matching archive instructions](REACT-PREVIEW-BUNDLE.md) or
[full candidate instructions](CANDIDATE-BUNDLE.md). Re-download only from
the trusted run, compare its independently recorded digest and full source
SHA, use a new private extraction parent, and inspect `bin/ccp-demo --version`.
Do not execute an unverified binary. Never rename a candidate as a signed
release.

### React interface does not appear or Chinese labels are squares

#### Symptom

The legacy Demo appears, an asset fails to load, or Chinese glyphs are not
readable.

#### Cause

The original binary has no React assets; even the React-tagged build needs
explicit opt-in. A minimal browser host may lack Chinese system fonts.

#### Fix

Use the exact [React build and extracted archive guide](REACT-PREVIEW-BUNDLE.md).
Select `-ui-react` for the React binary. Install a trusted OS-provided Chinese
font such as Noto Sans CJK SC if needed. Do not fetch an untrusted web font or
replace a missing build with a static mockup.

## Business verification

### HTTP unavailable or wrong Demo origin

#### Symptom

```text
DEMO_TRANSPORT_FAILED
DEMO_ORIGIN_INVALID
DEMO_HTTP_STATUS_UNEXPECTED
DEMO_MODE_MISMATCH
```

#### Cause

The process stopped, the URL does not match the allowed loopback HTTP form,
or the service is not the synthetic Demo.

#### Fix

Read the actual owned process's startup output. Verify the Demo without
sending credentials or following redirects:

```bash
python3 -B scripts/verify-demo.py --json --origin "$origin"
```

Set `origin` to the printed URL, including its actual port. A failed result
does not warrant mutating another process.

### Incorrect or stale observations

#### Symptom

```text
DEMO_SNAPSHOT_STALE
DEMO_OBSERVATION_STALE
DEMO_RECORD_COUNT_MISMATCH
DEMO_PROVENANCE_MISMATCH
DEMO_GPU_QUANTITY_MISMATCH
```

#### Cause

The verifier did not receive a current, independently expected synthetic
snapshot. An HTTP 200 or a zero quantity does not prove device availability.

#### Fix

Recheck the exact installed version, clock, origin and Demo mode. The
[verification contract](AGENT-QUICKSTART.md) expects three nodes and two GPU
resource reports, and unknown physical status. Record the actual error if
the same exact instance still fails. Do not substitute expected values for
missing data.

## Authorized Live Console

### Local configuration, login or upstream read failure

Use the existing complete launch arguments in the
[Live Console quickstart](../product/LIVE-CONSOLE-LOCAL-QUICKSTART.md).
The local `-check-config` check does not contact Kubernetes; the separately
authorized `-check-node-source` check makes a bounded read-only Node query.
These modes are mutually exclusive.

- HTTP 401: the session is not authenticated; sign in again with the current
  authorized administrator. Do not reuse a logged-out cookie.
- `SOURCE_CREDENTIALS` / `SOURCE_AUTHENTICATION`: check the authorized token
  and CA configuration without copying secrets into logs.
- `SOURCE_PERMISSION`: the current identity is not authorized for the Node
  read. Escalate to the actual resource owner; do not widen RBAC automatically.
- `SOURCE_UNAVAILABLE` / `SOURCE_INVALID`: check the configured HTTPS origin,
  reachability, response limits and upstream inventory. Do not treat partial
  or invalid data as an empty healthy cluster.

When finished, use the documented logout and stop only the owned process.

## Report a reproducible issue

Open the repository's [issue forms](https://github.com/avaargsh/compute-control-panel/issues/new/choose).
Include the source SHA/version, OS, operation, stable diagnostic code, expected
and actual result, and redacted evidence. Do not include credentials, cookies,
private endpoints, full cluster records or security vulnerabilities in public
issues; follow [SECURITY.md](../../SECURITY.md). Do not use a destructive
cleanup, migration, or provider smoke command as automatic repair.

# CCP candidate bundle — Linux local preview

This is an **unsigned, non-production candidate**, not a GitHub Release.
It contains five native Linux binaries, only the numbered SQL migrations from
the same source revision, the local Console preview guides, the private
no-overwrite report saver, the optional CCP native NVML probe source and
build guide, and a checksum manifest. No NVIDIA
header/library, prebuilt NVML helper, experimental Pool candidate SQL, test
fixtures, credential files, private keys, or full source tree are included.
A build SHA and checksum identify bytes; neither is a signature,
a complete software supply-chain attestation, or proof of production acceptance.

## Build from the integrated candidate source

Use a clean Git checkout and the Go toolchain pinned by the repository CI.
The package is for the native Linux OS/architecture, not a cross-build.
If the generated `bin/` directory already exists, use `make clean` first.

```bash
make package
```

The package builds only its five shipped binaries with the shared Make recipe,
with CGO disabled, no Go workspace, read-only module mode and the source SHA
as the candidate version. The separately delivered PD cleanup worker is built
by `make build` from source, not by this package. The output
is `dist/ccp-candidate-<source SHA>-linux-<arch>.tar.gz` plus the adjacent
`.sha256` file. The build date defaults to the source commit timestamp (or the
explicit valid `SOURCE_DATE_EPOCH`). This does not promise byte-for-byte
reproducibility. Existing bundles are not overwritten; `make clean` only
removes `bin/`, not `dist/`.

## Verify before extracting or executing

Download both files from the same trusted candidate CI run or local build.
GitHub Actions delivers them inside an artifact ZIP; compare its SHA-256
with the digest shown on the trusted artifact page before unpacking the two
files. The inner tarball and adjacent sidecar must remain together. Record
the full source SHA from the CI run, independently of the archive filename.
Also record the inner archive SHA-256 emitted by the trusted CI job
(`validated_candidate_archive_sha256`), not the digest of the outer artifact
ZIP or the downloaded sidecar.

### One-command pre-install check (recommended on Linux)

Use the trusted source checkout's `scripts/verify-candidate.py`
from this candidate revision (obtain it from the reviewed source separately,
not from the unverified archive). The verifier uses only Python 3.9+ standard
library, does not execute any bundled binary, and does not require Go. It checks
the outer SHA-256, exact candidate layout, all inner SHA-256 entries, and the
build revision, platform and contiguous numbered migrations starting at 0001.
It rejects unexpected paths, links, duplicate entries and existing destination directories.

```bash
revision=REPLACE_WITH_FULL_TRUSTED_SOURCE_SHA
digest=REPLACE_WITH_TRUSTED_INNER_ARCHIVE_SHA256
archive="ccp-candidate-$revision-linux-amd64.tar.gz"
mkdir -m 0700 "$HOME/ccp-previews" # first use only
python3 /trusted/ccp-source/scripts/verify-candidate.py --expect-source "$revision" \
  --expect-digest "$digest" --extract-to "$HOME/ccp-previews" "$archive"
cd "$HOME/ccp-previews/${archive%.tar.gz}"
bin/ccp-demo --version
bin/ccp-demo -addr 127.0.0.1:0
```

Expected marker: `candidate_verify=PASS` with the requested SHA, five binaries,
`executed=false`, `signature_verified=false` and `production=false`. Omit
`--extract-to` to verify without a persistent extraction. Open the exact loopback URL printed by
the Demo; the OS chooses a free port. Keep the extraction parent operator-owned
and not writable by other users. The checker stages data privately with a
256 MiB compressed and 512 MiB uncompressed limit; allow temporary disk space.
An interrupted extraction may leave an incomplete private directory: use a
new trusted parent or remove only that incomplete directory before retrying.
The independent digest pins the exact archive bytes, even if both the
downloaded archive and sidecar are replaced. For locally built or otherwise
independently trusted artifacts, omitting `--expect-digest` retains the
sidecar-only integrity and layout check. Neither mode is a signature or approval.
After extraction, compare binary version output to the trusted revision.

### Manual verification (without Python)

Replace the example filename with the exact artifact basename.

```bash
archive=ccp-candidate-REPLACE_WITH_SOURCE_SHA-linux-amd64.tar.gz
sha256sum -c "$archive.sha256"
tar -xzf "$archive"
cd "${archive%.tar.gz}"
sha256sum -c SHA256SUMS
cat BUILD-INFO.txt
bin/compute-control-panel --version
bin/ccp-console --version
```

The five expected binaries are `ccp-demo`, `ccp-console`,
`compute-control-panel`, `migrate`, and `kueue-observe`. Compare the
reported commit with the source and CI run. Do not extract or run untrusted
archives based only on a checksum delivered alongside them.

## Candidate linked-Go SBOM evidence

The existing candidate vulnerability gate also generates `candidate.cdx.json`
(CycloneDX 1.6) from the installation-validated artifact ID and independently
supplied archive SHA256. The collector re-verifies the archive into a private
directory, reads actual linked module metadata from each of the five Go
executables, verifies source/platform identity and module checksums against
the trusted checkout's go.sum, and records binary hashes. The retained
security report includes the SBOM, its SHA256, source/artifact binding and
schema validation verdict. CI validates the generated bytes against the
upstream CycloneDX 1.6 JSON Schema at specification commit
`e833d732337dd33aceb45ff1991f896796f1e5e7`, verifies all three schema digests
and checks graph reference integrity without network schema resolution.
The graph lists linked modules per binary, not the direct module dependency
graph; composition is explicitly incomplete. It does not inventory container
OS packages, native probe runtime dependencies or prove legal clearance,
signed release provenance or production readiness. Schema conformance does
not establish the completeness or accuracy of the software inventory.

## Verify an independently signed preview release

A maintainer-authorized Ed25519 signature may cover the exact release
archive's adjacent `.sha256` file (including its filename and newline).
Obtain the trusted public key PEM and its DER SHA256 fingerprint through an
independent authorized channel, not solely alongside the downloaded archive.
With OpenSSL supporting Ed25519, supply all three signature arguments as well
as the trusted release version and source SHA. Use a new private parent
directory to verify and install in one operation:

```bash
install_parent="$(mktemp -d)"
python3 /trusted/ccp-source/scripts/verify-candidate.py \
  --expect-version "$RELEASE_VERSION" --expect-source "$REVIEWED_MAIN_SHA" \
  --release-public-key "$TRUSTED_PUBLIC_KEY" \
  --release-key-fingerprint "$TRUSTED_KEY_FINGERPRINT" \
  --release-signature "$DETACHED_SIGNATURE" \
  --extract-to "$install_parent" "$archive"
```

The verifier checks the key algorithm and pinned fingerprint, signature over
the captured checksum bytes, and the archive bytes against that same digest,
before extraction. Continue only after the verifier reports
`release_verify=PASS`, `extracted=yes` and `signature_verified=true`. Use
the resulting directory under `$install_parent`, not a separate unsigned
extraction. Omit only `--extract-to` for verification without installation.
Omitting all signature flags retains the explicitly unsigned mode. Partial signature arguments fail closed. A successful
`signature_verified=true` proves only verification against the supplied
trusted key; it does not establish legal clearance, SBOM review, approval,
or production readiness. CI uses disposable keys, never a release key.

## Explicit SemVer preview release packaging (maintainer only)

The default package command and verifier continue to accept candidate archives
only. A separate explicit release mode is available after the repository's
governance, independent review, license/notice, vulnerability and supply-chain
requirements are satisfied. The local preflight does not establish any of
those requirements or prove that a fetched ref is current.

Before invoking it, obtain the reviewed final main commit and authorized
stable version from the release record, refresh the trusted remote main and
tag, and check out that exact commit in a private clean checkout. The tag
must already exist and point to that commit. Do not create or move a tag
merely to satisfy the checker. A tracked, nonempty regular LICENSE and NOTICE
are mandatory for release mode; their presence is not legal clearance.

~~~bash
# Set REVIEWED_MAIN_SHA and RELEASE_VERSION from the independent release record.
# RELEASE_VERSION has form vMAJOR.MINOR.PATCH, e.g. v0.1.0.
: "${REVIEWED_MAIN_SHA:?set reviewed full main SHA}"
: "${RELEASE_VERSION:?set authorized version}"
bash scripts/check-release-identity.sh "$RELEASE_VERSION" "$REVIEWED_MAIN_SHA"
bash scripts/package-candidate.sh --release "$RELEASE_VERSION" "$REVIEWED_MAIN_SHA"
archive="dist/ccp-release-$RELEASE_VERSION-$REVIEWED_MAIN_SHA-linux-$(go env GOARCH).tar.gz"
python3 scripts/verify-candidate.py --expect-version "$RELEASE_VERSION" \
  --expect-source "$REVIEWED_MAIN_SHA" "$archive"
~~~

Both modes require the same clean source and native Linux toolchain. Release
mode checks the local identity again before archiving and includes LICENSE and
NOTICE in the checksummed manifest. The release archive has a distinct
filename and all five binary versions carry the explicit SemVer and source
SHA. Release mode also includes `SBOM.cdx.json`: the same linked-Go inventory
used for CI candidates, generated from the actual staged binaries. The release
inventory does not hash its own containing archive; the checksummed manifest
and detached signature bind the SBOM bytes. After signed extraction, a
maintainer with the exact trusted source, its `go.sum` and pinned Go toolchain
can recompute the inventory without executing the installed binaries:

```bash
python3 -B scripts/collect-candidate-sbom.py --release-tree "$installed" \
  --expect-source "$REVIEWED_MAIN_SHA" --expect-version "$RELEASE_VERSION" \
  --verify "$installed/SBOM.cdx.json"
```

Require `release_sbom_verify=PASS`. CI verifies this after signed installation
and rejects a modified inventory. CI also requires
`sbom_schema_verify=PASS` with the digest of the exact embedded inventory
against the pinned official 1.6 schema. This is linked-Go evidence and schema
conformance, not complete dependency coverage or legal approval. Use the same
trusted verifier revision and supply both expected version
and source when verifying/extracting a release archive. The verifier does not
execute binaries; compare their version and embedded build metadata after
verification and before installation.

A successful release_bundle or release_verify marker still describes an
unsigned local preview (production=false). It does not publish, sign, attest
or authorize redistribution. Complete the independent release checklist,
including actual SBOM validation, vulnerability policy, signature and
provenance verification, and fresh final-main install evidence before any
distribution. Never rename a candidate as a release.

The Hosted release-contract job deliberately uses a derived temporary Git
commit and local v0.0.0 tag with fixture-only license texts when needed. That
job validates real compilation and packaging mechanics only; its archive is
discarded, not published, and its SHA differs from the source being tested.
Do not use rehearsal results as final release or license approval.

## Install the optional Kubernetes Node reader identity

The verified bundle includes the four-file `charts/ccp-console-reader/`
Helm chart (not a Console deployment). From the extracted bundle root,
follow [the reader chart guide](charts/ccp-console-reader/README.md) to
install, upgrade and uninstall the list-only ServiceAccount and RBAC.
The local Console still requires independently provisioned HTTPS/TLS,
short-lived credentials and authorized cluster access. No Secret, token,
workload or remote listener is shipped.

## Run a local preview

No database or cluster is needed for the synthetic Demo:

```bash
bin/ccp-demo -addr 127.0.0.1:8081
```

Open http://127.0.0.1:8081 on the same machine. For a first diagnostic task, follow the bundled [Demo quickstart](docs/product/DEMO-CONSOLE-QUICKSTART.md): filter by `huawei.com/Ascend910`, open a GPU resource report, then select **查看所属节点** to inspect its owning Node. The observations in this preview are synthetic.

The control-plane binary
without arguments serves only health and metadata; it does not mount the
Compute Pool API. The Live Console is an independent opt-in local HTTPS
preview and needs administrator-provisioned bcrypt/TLS and scoped read-only
Kubernetes credentials. Follow the bundled [Live Console quickstart](docs/product/LIVE-CONSOLE-LOCAL-QUICKSTART.md)
for that exact source revision. Use its extracted-bundle install option; a Go
SDK and source checkout are not needed to run the installed preview.

## Collect a local NVIDIA observation

On an independently authorized physical GPU host, build the optional native
helper from the verified bundle using the official NVML development files as
documented in the bundled [native probe guide](native/nvml_probe/README.md).
The CCP source `native/nvml_probe/main.c` is included; the NVIDIA header,
driver-compatible library and C compiler must be supplied separately by the
operator. No Go SDK or CCP source checkout is required for the installed
one-shot command. Configure trusted clean absolute executable paths and an
independently recorded space-separated set of expected GPU UUIDs (not derived
from the two collectors). Use the bundled report saver and a new filename in
an existing private operator-owned directory. This prevents a failed retry from truncating an
earlier successful observation (including when two saves race). The saver
uses Linux Bash and GNU coreutils on a filesystem supporting hard links; it runs the same installed binary with
the same identity and collector checks. From the verified bundle root:

```bash
export CCP_NVML_PROBE=/trusted/bin/ccp-nvml-probe
export CCP_NVIDIA_SMI=/usr/bin/nvidia-smi
: "${CCP_EXPECTED_GPU_UUIDS:?set the independent physical GPU inventory}"
export CCP_EXPECTED_GPU_UUIDS
mkdir -m 0700 "$HOME/ccp-observations" # first use only
reports="$HOME/ccp-observations"
scripts/save-gpu-observation.sh --observe-nvidia "$reports/observation.json"
```

The one-shot command emits a JSON report of both intervals and raw memory,
temperature, ECC, GPU utilization and memory access activity readings when the
expected UUID set and total memory match, with an explicit unsigned/non-authoritative
status. Rebuild the native helper from this exact bundle: the former five-column
helper is not accepted. Activity fields are nullable (explicitly unsupported);
measured 0% is valid. The memory activity percentage is not framebuffer occupancy,
and each activity reading is a single driver sample, not independently corroborated
by SMI. For a local human-readable view of the private report (with jq installed):

```bash
jq -r '.comparison.nvml.Devices[] |
  [.UUID, .UsedBytes, .TotalBytes, (.TemperatureC // "unsupported"),
   (.GPUUtilizationPercent // "unsupported"),
   (.MemoryActivityPercent // "unsupported")] | @tsv' "$reports/observation.json"
```

Columns: UUID, used bytes, total bytes, temperature (°C), GPU activity (%),
memory access activity (%). Alternatively, collect a fresh private observation
as a self-contained, responsive HTML report:

```bash
scripts/save-gpu-observation.sh --observe-nvidia --html "$reports/observation.html"
```

Open `$reports/observation.html` locally in a browser. It displays the exact NVML bytes,
approximate B/MiB/GiB and occupancy, separate GPU and memory activity, SMI memory,
temperature, ECC and UTC sampling intervals. A unit-preserving NVML reading
summary shows the largest observed framebuffer ratio, GPU activity, memory
access activity and temperature, along with the number of records with nonzero
uncorrectable ECC counts. Measured/unsupported counts distinguish zero from
missing readings. The detail links locate one representative maximum (exact
framebuffer ratios are compared before display rounding; ties are shown) or
the first nonzero ECC record. No thresholds, new-fault conclusions, availability
or cross-device totals are inferred. The first-screen device link opens
the compact device index, which compares
readings across GPUs, distinguishes unsupported values from measured zero, and
links each UUID to its detailed card using only local document fragments. It
contains no scripts or remote
assets and is not an automatically refreshed dashboard. This invocation collects
a new sample; it does not convert an earlier JSON file. JSON remains the default.
No Live Console route or time-series collector is
enabled by this command. Any failure exits nonzero without a report, database
access or a listener. Do not upload
raw host inventory without authorization. This is not a signed Pool evidence
publisher and cannot grant capacity. The packaged CLI smoke uses CPU-only
fixtures, not a physical driver.

### Capture a private NVIDIA host acceptance receipt (CCP-09)

After independently verifying and extracting the candidate or signed preview,
and configuring the trusted native helper, SMI and independent UUID set above,
record a reviewer-supplied full source SHA (not one discovered from the installed
binary) and collect on the authorized physical host:

```bash
: "${CCP_EXPECTED_SOURCE_SHA:?set the reviewed full source SHA}"
export CCP_EXPECTED_SOURCE_SHA
scripts/save-gpu-observation.sh --observe-nvidia --host-evidence "$reports/host-evidence.json"
```

This optional local-only JSON mode requires Python 3 on Linux. It rechecks
the extracted checksum manifest before collection, requires the observation's
complete build identity to match the expected source and bundle metadata, and
records SHA-256 fingerprints of the manifest, build metadata, installed CCP executable, bundled
native source, locally built probe and SMI executable before and after the
collection. It includes the original validated UUID/total-memory comparison
and a separate bounded, read-only SMI sample of driver version and current
and pending MIG mode for exactly the same UUID set. The two time intervals
are distinct; the result is not an atomic driver snapshot or proof of probe
build provenance. Enabled, pending-enabled and unsupported MIG values are
recorded rather than classified as safe whole-GPU capacity.

The receipt has schema `ccp.nvidia-host-evidence.v1`, remains mode 0600,
and is published only if the complete operation succeeds. Existing paths
are never replaced. A manifest mismatch, unexpected build, incomplete or
malformed driver metadata, failed comparison or changed executable rejects
the receipt. `HOST_EVIDENCE_CONFIG`, `HOST_EVIDENCE_IDENTITY`,
`HOST_EVIDENCE_INTEGRITY`, `HOST_EVIDENCE_OBSERVATION`,
`HOST_EVIDENCE_DRIVER` and `HOST_EVIDENCE_INVALID` identify the failed phase.
Correct the trusted configuration and use a new filename on retry.
This mode does not imply signature verification: retain the independent
archive verification receipt/digest and the operator's inventory, official
header/library provenance, visibility restrictions and Node identity separately
for review. Do not run it on a shared/tenant-selected bundle or with
untrusted executable paths. Do not upload the private output without approval.

An example local inspection (jq optional):

```bash
jq '{source_sha, sha256, driver_metadata, physical_gpu_verified, operator_review_required}' "$reports/host-evidence.json"
```

The envelope explicitly keeps `physical_gpu_verified=false`,
`local_host_attested=false`, `signed=false`, `capacity_authority=false`
and `operator_review_required=true` even on successful collection. Only an
independently authorized actual physical-host review can accept CCP-09.
For the Kubernetes Node identity bracket, run the separate Node-bound
observation below on the same host; this receipt itself neither contacts
Kubernetes nor accesses a database, installs a driver, changes MIG mode,
grants a device, or submits a workload. The installed CPU-fixture smoke
checks the receipt mechanics only.

### Bind the observation to a fixed Kubernetes Node

This optional mode requires a locally trusted deployment on the same physical
host and an independently recorded Node name and UID, plus a pinned HTTPS
Kubernetes API origin and CA file. Provision a separate ServiceAccount with
only core/v1 `get` for the specific Node (`resourceNames`); no list, Pod access
or mutation is needed. Use trusted regular credential files.

```bash
export CCP_GPU_API_SERVER=https://kubernetes.example:6443
export CCP_GPU_API_CA_FILE=/run/secrets/kube-ca.crt
export CCP_GPU_API_TOKEN_FILE=/run/secrets/ccp-node-reader.token
export CCP_GPU_NODE_NAME=worker-01
: "${CCP_GPU_NODE_UID:?set independently verified Node UID}"
export CCP_GPU_NODE_UID
# Retain the native helper, SMI and expected UUID configuration above.
scripts/save-gpu-observation.sh --observe-node-nvidia "$reports/node-observation.json"
```

The command brackets the native comparison with two Node GETs and rejects a
changed UID, deletion, resourceVersion drift, API denial or collector failure.
Invalid local collector path configuration or malformed, missing or duplicate
expected UUIDs are rejected before contacting the Kubernetes API. Both
collector paths must resolve to different regular files with executable bits;
symlinks or hard links to the same file are rejected. Trusted symlinks to
different executables remain supported. This check does not attest file or
driver integrity; operators must protect paths and libraries against replacement.
A report records the pinned API Node identity and bracket interval, but has
`local_host_attested=false`, `signed=false` and `capacity_authority=false`.
It is not cryptographic evidence that the local device belongs to this Node
or cluster. Establish that independently; never use this mode remotely with
another machine's Node identity. No database or HTTP listener is started.

The same pinned Node checks apply to the optional private HTML output:

```bash
scripts/save-gpu-observation.sh --observe-node-nvidia --html "$reports/node-observation.html"
```

This adds the API Node UID, resourceVersion and bracket interval to the report;
it does not attest local hardware identity. Both HTML formats include private
inventory identifiers. Do not serve them publicly or upload them without
authorization. Collection failure emits no HTML report.

### Collect native GPU readings and scoped kubelet references together (Linux)

Use a locally trusted Node-bound deployment with the native and pinned API
configuration above. For this mode the dedicated observer ServiceAccount
additionally needs core/v1 `list` Pods in exactly one approved namespace.
Use a protected local kubelet PodResources v1 Unix socket; the endpoint must
be a filesystem socket with a root peer. Do not expose it over a network or
allow tenants to choose the socket, namespace, API endpoint, or executables.

```bash
export CCP_GPU_NAMESPACE=approved-workloads
export CCP_GPU_PODRESOURCES_SOCKET=/var/lib/kubelet/pod-resources/kubelet.sock
scripts/save-gpu-observation.sh --observe-node-gpu "$reports/scoped-node-gpu.json"
```

For a private browser-readable report of a fresh collection with the same
configuration and identity checks:

```bash
scripts/save-gpu-observation.sh --observe-node-gpu --html "$reports/scoped-node-gpu.html"
```

Open the file locally. The first-screen workload link opens a compact index
of namespace-scoped correlated Pods. Select a Pod to see its UID and revision
alongside separate plugin ID and DRA Claim name reference groups by container;
return to the workload index or the distinct physical-device index. Counts
describe positive reference records, not GPUs or
allocations; even repeated device IDs are kept as separate references. Empty
lists do not prove free capacity or release. The report includes the actual
NVML, SMI and kubelet collection intervals; device activity is not attributed
to a Pod or namespace. JSON remains the default, and HTML does not add access
to any data source, listener or remote asset. Treat all identifiers as private.

The command reads the pinned Node and scoped Pods, collects both local NVIDIA
readings, then reads kubelet List, and finally re-reads the Node and scoped
Pods in one bounded identity bracket. Either the complete report succeeds or
no observation is returned. It preserves plugin IDs and DRA claim names as
opaque positive references, with no inferred UUID mapping, claim UID, release,
FREE, health or capacity conclusion. Other namespaces are not returned.
The raw report includes device and Pod identifiers: keep it private. It is
unsigned and not a host attestation or capacity authority. The disposable
Kind acceptance uses real API and kubelet, simulated DRA and CPU native
fixtures; only actual hardware testing can establish physical GPU evidence.

### Collect a bounded series on the node (CCP-11)

With the same independently pinned Node, GPU inventory and read-only
credentials, collect successive private JSON observations from the verified
installation:

```bash
# Existing 0700 caller-owned reports directory; 12 samples, 60 s between samples.
scripts/save-gpu-observation.sh --observe-node-nvidia --series 12 60 "$reports"
```

The series supports the three existing observation modes (JSON only;
`--html` and `--host-evidence` are separate one-shot options). COUNT must be
1–120 and DELAY_SECONDS 1–3600, both decimal integers without leading zeroes.
A fresh mode-0700 `series.XXXXXXXX` subdirectory is created under the
private root. It contains `plan.txt`, numbered mode-0600 observations
`0001.json`, `0002.json`, etc., and `complete.txt` (an atomic completion
marker containing the original plan) only after every requested sample was
successfully published. The next invocation always creates a new directory;
it never resumes, truncates or overwrites an earlier series.

Each sample runs the installed one-shot command afresh, so the API token file
is reread and the same pinned Node UID and complete per-sample identity
bracket are required. A Node resourceVersion may differ between successful
samples, never within a sample. The delay begins after the prior observation
is published, not at a fixed wall-clock tick; sampling and delays are serial,
not overlapping within one series. Different independently launched series
are not coordinated. The first failure exits nonzero and leaves earlier
successes and the plan, with no completion marker and no later attempts.
Cancellation (INT/TERM) stops the loop promptly during the delay; during
a foreground collection, direct shell cancellation may wait for that bounded
attempt to finish. Process-group termination also stops the active child. An abruptly killed run may leave a private temporary
file; absence of the completion marker means incomplete, not zero GPUs.
Check each observation's actual intervals rather than assuming regular
sampling, and never interpolate missed readings.

The tool prints only a generated run name, requested/saved counts and
status; it does not expose GPU UUIDs, Node identity, file paths or credentials
in normal status messages. Every individual report remains unsigned and
non-authoritative. The plan and completion marker describe local collection
only: neither grants capacity, proves host identity, signs evidence, measures
availability, or attributes GPU activity to a Workload. Do not aggregate or
upload the private inventory without independently authorized review.

#### Optional operator-managed systemd timer

A long-running node process is unnecessary for this preview. On an approved
Linux host, an administrator can schedule independent one-sample series using
an ordinary oneshot service. These example units are not installed by CCP;
replace the reviewed bundle root, provision a dedicated non-root OS account
and a protected `/etc/ccp/node-observer.env` with the Node/inventory settings
above. The account needs read access to exactly the approved GPU driver
interfaces and scoped credential files; do not add broad RBAC or privilege
to bypass access errors. Keep installed binaries and all ancestors protected.
The service must not share Console or database credentials.

```ini
# /etc/systemd/system/ccp-node-observer.service
[Unit]
Description=CCP private read-only node GPU observation
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
User=ccp-observer
Group=ccp-observer
UMask=0077
StateDirectory=ccp-gpu-observations
StateDirectoryMode=0700
EnvironmentFile=/etc/ccp/node-observer.env
ExecStart=/opt/ccp/REVIEWED_BUNDLE/scripts/save-gpu-observation.sh --observe-node-nvidia --series 1 60 /var/lib/ccp-gpu-observations
TimeoutStartSec=60s
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
```

```ini
# /etc/systemd/system/ccp-node-observer.timer
[Unit]
Description=Schedule CCP private node GPU observations

[Timer]
OnBootSec=1min
OnUnitInactiveSec=60s
Unit=ccp-node-observer.service

[Install]
WantedBy=timers.target
```

Review the configuration and first run the service manually **on the approved
test host**; inspect its exit status and journal for the generated run name
and completion verdict (not raw inventory). Only then enable the timer if
authorized. One service unit does not run overlapping invocations; monitor
failed runs and stop the timer on repeated authorization or identity errors.
Stop the timer and service before changing the bundle, trust, Node, or
credentials. CCP does not delete historical reports: provision explicit
operator-controlled retention and disk limits/alerts before unattended use.
The service has no server, database, scheduler or remote export. These are
operational examples, not evidence that a host has been deployed or that
physical GPU collection succeeded.

### Diagnose a failed GPU observation

All three one-shot GPU commands return exit status 1 on collection failure,
without a usable report on stdout. The bundled saver publishes only a
successful, nonempty report (mode 0600), never overwrites an existing
filename, and removes its temporary file on ordinary failure. If it is
forcibly killed, a private hidden temporary file may remain; do not treat it
as a complete observation. Use a trusted private directory and protect its
ancestors from replacement. Direct invocation of the binary remains
supported for pipelines, but shell `>` opens/truncates its target before
the collector runs; do not redirect directly onto earlier evidence. Collector
stderr contains a fixed `reason_code` and a repair hint, never the raw collector/API
error, a UUID, Kubernetes credential, private path or memory reading. Check
the phase first, then rerun only after correcting the authorized local
configuration.

| Diagnostic | What to check |
| --- | --- |
| `GPU_LOCAL_CONFIG` | Two distinct trusted executable files and the independent UUID list |
| `GPU_SCOPE_CONFIG`, `GPU_SOCKET_CONFIG`, `GPU_PLATFORM_UNSUPPORTED` | Linux, fixed Node/namespace and protected local socket |
| `GPU_API_CONFIG` | Pinned HTTPS origin, CA and token file configuration |
| `GPU_IDENTITY_BEFORE`, `GPU_IDENTITY_AFTER` | Network, pinned Node UID and approved GET/list RBAC before/after collection |
| `GPU_NVML_FAILED`, `GPU_SMI_FAILED` | Native helper or SMI, installed driver and valid bounded output |
| `GPU_INVENTORY_MISMATCH` | Independently recorded UUIDs and total memory agreement |
| `GPU_PODRESOURCES_FAILED` | Local root-peer kubelet PodResources v1 socket |
| `GPU_IDENTITY_CONFLICT` | Changed identity/revision, scope or collection interval |
| `GPU_COLLECTION_CANCELLED`, `GPU_COLLECTION_TIMEOUT`, `GPU_OBSERVATION_FAILED` | Cancelled, timed-out or otherwise incomplete observation |

Do not broaden RBAC or relax socket restrictions to make a diagnostic pass.
A successful report is still unsigned and non-authoritative; a failed report
does not prove that any physical GPU is missing, unhealthy or free.

## Rehearse database installation with the extracted bundle

Use PostgreSQL 16 or newer and the matching numbered SQL files already in
the verified bundle. Neither extracting the archive nor running the Demo
applies migrations. No Go SDK or source checkout is required for this
numbered-schema rehearsal.

On a **fresh, isolated disposable PostgreSQL instance only**, a DBA must
provision the six existing restricted roles before running migrations
0013, 0015, 0017, 0022, 0023 and 0024. These roles are cluster-wide; do not
run the following statements on shared or production databases. The
statements match the source README and set neither passwords nor role
memberships. Runtime credentials must be provisioned separately.

```sql
CREATE ROLE ccp_provider_audit_owner NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
CREATE ROLE ccp_host_identity_guard_owner NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
CREATE ROLE ccp_host_session_guard_owner NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
CREATE ROLE ccp_host_session_writer LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
CREATE ROLE ccp_kueue_job_binding LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
CREATE ROLE ccp_dra_receipt_ingest LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
```

From the verified extracted bundle root, with the isolated database connection
provided through a private DBA-controlled environment:

```bash
set -euo pipefail
ccp_bundle="$(pwd -P)"
export MIGRATIONS_DIR="$ccp_bundle/migrations"
: "${DATABASE_URL:?set the authorized disposable migration connection}"
"$ccp_bundle/bin/migrate"
"$ccp_bundle/bin/migrate"
unset DATABASE_URL
```

Expect the second run to report `applied=[]`. Do not echo the connection
string, use CI fixture passwords, or pass the administrator connection to a
runtime service. Use independently verified TLS for nonlocal databases.
The runner records checksums and commits migrations individually; a later
migration failure does not undo earlier committed migrations. On failure,
stop, record the source SHA, migration name, and sanitized error; do not
edit applied SQL or the migration ledger. There is no dry-run or down
migration command. Existing databases require independent DBA review of
roles, a backup and a tested restore procedure before upgrade.

The Pool database preflight command checks already-provisioned candidate
credentials only. Experimental Pool candidate SQL is deliberately **not**
included in the archive or installed by the numbered migration runner.
The archive-backed CI rehearsal appends candidate SQL only to an isolated
temporary migration directory to exercise the prospective schema. That
rehearsal is not a supported installation recipe for Pool. Do not manually
promote candidate SQL or use administrator credentials as service credentials.

Independent review, main-branch governance, physical GPU evidence, and
production deployment acceptance remain separate gates.

### Third-party license collection in release mode

Stable release-mode archives additionally require `THIRD-PARTY-LICENSES.txt`.
The packager derives the exact linked Go modules from the five built binaries,
checks module checksums against the committed go.sum, collects upstream legal
texts and conservatively includes Go toolchain legal documents, grouping only
byte-identical texts. Candidate-mode archive contracts remain unchanged. This
filename-based inventory is not package-level legal clearance or proof that
all toolchain components are linked. Maintainers must review the actual release
inventory, applicable copyright notices and any separate container/native
components before distributing the release.

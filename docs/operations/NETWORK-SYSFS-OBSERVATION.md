# Local Network Fabric observation (P0 candidate)

This is a source-build, Linux-only, read-only collector. No CCP listener, API,
scheduler, new allocation authority, migration, device configuration, or release
bundle is changed.

```sh
# Use the repository's pinned Go toolchain.
go build -o /tmp/network-observe ./cmd/network-observe
/tmp/network-observe --version
/tmp/network-observe -sysfs-root /sys
```

Run from an operator-approved host with a readable, genuine sysfs mount and the
intended network namespace. The alternate root is also useful for offline
fixtures, **not** a tenant-supplied filesystem. Captures contain host-local
network identifiers; do not publish them indiscriminately.

## Facts and limits

- Linux network interfaces: name, ifindex, raw operational state.
- Direct PCI relationship: match the class device directory identity with the
  PCI bus directory, not the spelling of a symlink. Preserve BDF and optional
  kernel NUMA node (0 is valid; -1 is explicitly unknown; absent is omitted).
  No guessed PCI parent of a virtual/auxiliary device.
- RDMA class presence is explicit (absent differs from present but empty).
  For each HCA and port, report raw logical/physical state, link layer and
  kernel-reported port rate; do not infer RoCE version from Ethernet or count
  that rate as measured bandwidth. The optional GID-to-netdev list preserves
  GID index and reported name. Kernel EINVAL on an unpopulated/unassociated
  index leaves the name absent; missing directory is represented separately.
  Names remain raw references, not authenticated mappings.
- Start/end are local collection times, not sensor sample timestamps. sysfs
  is non-atomic: hotplug/reconfiguration may change values during collection.
  A required read or malformed/oversized input fails the frame; no partial
  successful output. Collection checks a 10-second context deadline between
  bounded reads, not a guarantee to interrupt a blocked kernel driver.
  Directory and aggregate GID limits bound resource use.
- Source is the local mount and network namespace, not an authenticated
  CCP HostIdentity. Empty inventory is not proof of physical absence or capacity.

See the Linux kernel [stable ABI (sysfs-class-infiniband)](https://docs.kernel.org/admin-guide/abi-stable.html)
and [testing ABI (sysfs-class-net/sysfs-bus-pci)](https://docs.kernel.org/admin-guide/abi-testing.html)
for interpretation. Check the actual kernel and vendor driver in the lab.

## Acceptance and next gate

Fixture tests use a representative symlinked sysfs layout; test explicit NUMA
zero/unknown/absence, multiple RDMA ports, GID order, invalid/missing reads,
outside-root symlinks and cancellation. CLI tests verify JSON output and no
successful JSON when collection fails. They do not establish compatibility
with an actual NIC, RDMA fabric or MetaX C500 host.

Before consuming this in scheduling, correlate authenticated existing
HostIdentity/Node UID and native GPU PCI BDF, verify namespace and hardware
coverage, and independently benchmark communication (ib_write_bw,
ib_read_bw or vendor-supported collective tests). Derive fabric role and
failure domain from independently provisioned topology. Never use this raw
snapshot alone as a permit or reservation.

## Host-bracketed GPU / NIC locality candidate (P0-B)

The unmounted Linux in-process `ObserveHostNetworkTopology` API reuses the
existing HostLivenessReceipt contract. It requires an independently
authorized HostIdentity scope, a trusted local sysfs-root route and a
bounded, pre-provisioned mapping of native GPU IDs to exact canonical PCI
BDF and PCI vendor/device IDs. The local root and GPU IDs **must** be
verified by the infrastructure operator or an independently authenticated
native adapter; callers must not accept them from tenant input. A host
liveness receipt does not authenticate the mount or native device IDs.

Fresh authorized heartbeat/Node Lease/heartbeat observations bracket one
sysfs collection. Both receipts must match the exact source epoch, sequence,
recorded time, Node version and Lease identity/version. The earliest receipt
expiry and configured overall window bound the entire result; no cached
receipt or partial result. The underlying kernel reads are non-atomic.

Only the explicitly mapped PCI functions are read, from the same open root
and PCI directory index as NIC/HCA facts. Vendor/device must match the
provisioned values; the adapter accepts the standard PCI display (0x03) and
processing accelerator (0x12) base classes only. Other classes are not
supported in this slice. The class is a sanity check, not native GPU
discovery or evidence that a function is a physical whole GPU. The mapping
must be independently refreshed when hardware or host identity changes.

Each native GPU ID is associated with each distinct observed direct NIC/HCA
PCI BDF exactly once. The relation is SAME_REPORTED_NUMA,
DIFFERENT_REPORTED_NUMA, or UNKNOWN_REPORTED_NUMA. Missing and -1 NUMA both
produce unknown relation, not distance zero. Conflicting alias readings or
overlapping GPU/network BDFs reject the entire projection. Virtual or
auxiliary devices without a direct PCI relationship remain in raw network
facts, not in the locality projection. Empty relations are not a complete
inventory or proof of hardware absence.

No inference of PCIe switch depth, ACS/IOMMU isolation, GPUDirect support,
RoCE version, fabric role, bandwidth or scheduling eligibility follows
from these relations. This is not a new listener, scheduling hook, native
MetaX/NVIDIA device mapping adapter, or signed inventory writer. Existing
`network-observe` JSON output is unchanged. Before mounting the scoped
reader, provision actual restricted HostObserver/Kubernetes readers and
verify the local mount and GPU-to-BDF mapping on an operator-approved host.

## RDMA counters and observed increment rates (P0-C1)

Use the same source-build command with an explicit two-read interval; the
default topology JSON remains unchanged.

```sh
/tmp/network-observe -sysfs-root /sys -rdma-interval 1s
```

The interval is 100 ms to 30 s; both collections have a 10 s context budget,
and the overall window is bounded by the requested interval plus 20 s.
No device reset or network load is generated. Only the standard Linux
`class/infiniband/<hca>/ports/<port>/counters` attributes are read. The
source is local and non-atomic; the operator must independently verify
host scope, namespace, driver behavior and actual device coverage.

| Counters | Output delta unit |
| --- | --- |
| port_xmit_data, port_rcv_data | bytes (raw increment multiplied by 4) |
| port_xmit_packets, port_rcv_packets, port_xmit_discards | packets |
| port_rcv_errors, symbol_error | errors |
| link_error_recovery, link_downed | events |
| port_xmit_wait | raw ticks (no conversion to congestion percentage) |

The result retains both raw counter values as decimal JSON strings (including
explicit zero), presence, read start/finish, HCA name, kernel node GUID, port,
and raw link metadata. The actual duration between each counter's read
completions, not the requested sleep, is used for the approximate
`per_second` rate. A raw value may represent a cached driver value and the
read completion is not a hardware sample timestamp. There is no aggregate
bandwidth or available-capacity claim.

Kernel ABI reference: [stable sysfs-class-infiniband](https://docs.kernel.org/admin-guide/abi-stable.html).
The upstream PMA interface includes narrower fallback counters; see
[Linux stable sysfs.c](https://kernel.googlesource.com/pub/scm/linux/kernel/git/stable/linux-stable.git/+/34229b277480f46c1e9a19f027f30b074512e68b/drivers/infiniband/core/sysfs.c).
Values equal to a known legacy-width ceiling or UINT64_MAX are treated as
possible saturation and produce no rate; driver-specific width is not
inferred. Data scaling overflow is rejected per counter without losing raw
values. Missing/unsupported attributes are not synthesized as zero.
An absent attribute and a reported unsupported read (EINVAL/EOPNOTSUPP)
are distinct. Permission, malformed, and unexpected read errors fail the
whole window.

A visible decrease on any comparable counter suppresses all derived port
deltas because a reset or wrap may affect other counters. No guessed wrap
correction. Link metadata change or counters-directory availability change
also withholds all port deltas. Device/port/GUID membership or observed
directory/attribute identity replacement rejects the entire joined window.
The same open root and pinned per-port directories are used, but identity
comparison across reads cannot detect all transient replacements, hardware
resets whose new values exceed old values, saturation/wrap between samples,
or driver caching. This is not an authenticated host binding or a measured
fabric bottleneck; it may miss events even when the diff is monotonic.
No counters_ext, vendor hw_counters, Prometheus listener, scheduler, or
allocation authority is introduced in this increment.

## Host-scoped RDMA window (P0-C2)

The in-process, unmounted `ObserveHostRDMACounters` projection reuses the
existing `HostNetworkRoute` and authorized HostLiveness readers. It does
not change CLI arguments or JSON. A caller must first provision the trusted
host/cluster/Node UID and local sysfs visibility, and separately verify
native GPU ID-to-BDF mappings and project authorization. The caller chooses
a counter interval of at least 100 ms and strictly less than a total window
of at most 30 s. The interval, both topology reads and counter reads, and
the final authorized receipt must all fit the earliest expiry.

The sequence under one opened sysfs root is:

1. Fresh scope-matched host liveness receipt.
2. Network inventory and explicitly mapped GPU PCI/NUMA facts.
3. First standard RDMA counter frame, cancellable wait, second frame.
4. Re-read network and mapped GPU observations.
5. Fresh host liveness recheck, with identical epoch, sequence, recorded
   time, Node version, and Lease UID/version. No receipt-window extension.

Both topology endpoints record and recheck the observed directory identities
(including enumerated PCI functions, NICs, HCAs, ports and GID directories).
A matching topology requires equality of all reported facts except timestamps,
including PCI/NUMA, ifindex, operstate, port state/rate and GID references.
Each counter frame joins its adjacent topology by matching HCA and port
directory identities, membership and raw link metadata, not just names.
An observed topology change, unmatched member, invalid receipt, expiry or
required error returns no successful host projection, including no partial
rates. The raw counter window retains its normal missing/discontinuity/
saturation/overflow distinctions. An absent or empty RDMA class remains
distinct; no direct PCI link means no direct PCI attribution. The projection
returns both topology endpoint timestamps, the counter window, GPU/NUMA
relations and the earliest expiry. Consumers must not use stale results.

This is intentionally conservative: unrelated observed PCI or interface
changes can invalidate the window and a normal heartbeat advance requires a
fresh attempt. Matching endpoints do not prove continuity; inode reuse,
transient replacements/state changes, driver caching, counter
resets/wraps, namespace mismatch or an incorrect trusted route can evade
observation. This is not a signed physical-host binding, network benchmark,
resource ownership or an admission permit. No exporter, API mount,
persistence, workload authorization, scheduler or allocation writer is
introduced. Native GPU mapping, actual restricted HostObserver and Kubernetes
reader provisioning, and real MetaX/other hardware validation remain gates
before mounting this projection.

## Read-only RDMA evidence diagnostics (P0-D1)

An explicit opt-in mode retains the original raw window alongside a
deterministic per-port interpretation:

```sh
/tmp/network-observe -sysfs-root /sys -rdma-interval 1s -rdma-diagnose
```

`-rdma-diagnose` requires a valid nonzero counter interval; both existing CLI
output shapes remain unchanged unless this option is supplied. The output has
`observation` (original counter window) and `diagnostics` (coverage and
per-port findings). This is the same local, non-atomic observation source,
not a host-bound or workload-bound diagnosis. The in-process, unmounted
`ObserveHostRDMADiagnostics` instead performs a fresh P0-C2 observation and
retains its scope, both topology endpoints, GPU/NUMA relations, counter
window and original expiry. A failed or expired bracket returns no report.
No route or physical identity is authenticated by the diagnostic calculation.

Per-port identities reference the exact HCA name, port and node GUID in
the raw window. The report includes:

- Coverage: `RDMA_CLASS_ABSENT`, `NO_RDMA_PORTS_OBSERVED`, or
  `PORTS_OBSERVED`, never a claim of complete physical inventory.
- Endpoint link classification: exact recognized logical/physical state
  text only (`ACTIVE_LINK_UP_REPORTED`, `NON_ACTIVE_OR_NON_UP_REPORTED`,
  or `UNKNOWN_REPORTED_LINK_STATE`). The original metadata and its change
  flag remain visible, even when counter comparison is invalid.
- Traffic status: positive comparable increment in any of the four data/
  packet counters; no increment observed only if **all four** are comparable
  and zero; otherwise insufficient traffic evidence.
- Counter signal status: positive comparable increment in at least one of
  the six signal counters; no increment observed only if **all six** are
  comparable and zero; otherwise insufficient signal evidence.
- Count of comparable counters and every unavailable counter's exact
  suppression status. The original raw readings preserve absent versus
  unsupported, zero, saturation, overflow, and discontinuity.

| Positive comparable counter | Finding code |
| --- | --- |
| port_xmit_wait | TRANSMIT_WAIT_TICKS_INCREASED |
| port_xmit_discards | TRANSMIT_DISCARDS_INCREASED |
| port_rcv_errors | RECEIVE_ERRORS_INCREASED |
| symbol_error | SYMBOL_ERRORS_INCREASED |
| link_error_recovery | LINK_ERROR_RECOVERY_INCREASED |
| link_downed | LINK_DOWN_EVENTS_INCREASED |

The rules use only increments produced by the existing derivation; before
interpretation the implementation rederives and checks the delta/metadata
consistency against the raw readings. Positive findings point to their raw
counter evidence; unavailable or suppressed counters cannot produce a
finding. A positive signal can coexist with missing counters. The absence
of a positive finding is not a health check or proof of no traffic.

Reference: [Linux stable RDMA sysfs ABI](https://docs.kernel.org/7.0/admin-guide/abi-stable.html)
and [kernel state formatting](https://kernel.googlesource.com/pub/scm/linux/kernel/git/stable/linux-stable.git/+/34229b277480f46c1e9a19f027f30b074512e68b/drivers/infiniband/core/sysfs.c).
Wait ticks are not elapsed seconds or a congestion percentage. Discard
increments do not prove congestion rather than other port conditions, and
link/error increments do not establish root cause. These signals are
driver-reported facts requiring hardware validation. Neither a reported
active state, a zero rate, nor positive signals establish saturation,
end-to-end loss, available capacity, GPUDirect reachability, or a workload
bottleneck. No per-port or fabric-wide health verdict, scoring, utilization,
vendor RoCE/PFC/ECN interpretation, automatic remediation, or scheduling
authority. Use independent switch/transport/workload and controlled
benchmark evidence for actual bottleneck attribution.

## Scoped RDMA diagnostic evidence consumption (P0-D2)

Use `ObserveHostRDMADiagnosticEvidence` when an in-process read-side
consumer needs to distinguish a fresh host diagnostic from a retained
report. It collects through the existing P0-D1/P0-C2 path, retains the
original bracketed host receipt privately, and owns the exact serialized
report bytes. The opaque handle has no report-import constructor and
cannot be reconstructed from serialized JSON. Existing local CLI output
and raw observation APIs are unchanged; their reports are not this handle.

For **each** consumption, call `evidence.Read(ctx, expectedScope,
readLiveness)` after independently authorizing the requested project and
host route. The expected scope must match all five original fields
(tenant, host, provider, cluster scope and Node UID). A new authorized
liveness read must return an observation made within this read attempt,
with the original epoch, sequence, recorded time, Node resource version,
and Lease UID/resource version. Cached receipts, invalid scope, changed
source facts, failed reads, expiry and cancellation return an error and
no successful envelope. The reader receives a deadline capped by the
original evidence expiry.

The returned `HostRDMADiagnosticConsumption` has five fields:

| Field | Meaning |
| --- | --- |
| `schema` | `ccp.network.rdma-diagnostics.v1` |
| `evidence_id` | `sha256:` plus lowercase hex SHA-256 of the exact compact report bytes |
| `checked_at` | time of the successful consumption check |
| `valid_until` | exclusive earliest original expiry and fresh receipt expiry |
| `report` | original scoped host diagnostic, including raw counters, topology endpoints and original expiry |

The byte digest identifies the original report, not the whole envelope;
a later read does not extend the original deadline. Each returned report
is an independent byte copy. A downstream evidence reference must use
the scoped report ID plus HCA, port, node GUID and counter name; HCA names
alone are not cross-node identities. Consumers must use exact integers
for raw counter values, not lossy floating-point conversion. A digest is
not a signature, authentication, proof of counter continuity or a grant.

This is an unmounted in-process contract with trusted readers and a verified
clock basis. It does not ingest untrusted JSON, provide transport integrity,
persist reports, implement a revocation fence or reobserve physical hardware
on consumption. Even within `valid_until`, the snapshot must not be used as
a reusable authorization permit. Each later consumption needs another fresh
check. No cross-node performance correlation, allocation decision, switch
telemetry, workload attribution or bottleneck inference is introduced.
Independent route provisioning, real hardware/driver evidence and controlled
transport/workload measurements remain prerequisites for broader conclusions.

## Cross-node RDMA measurement-window coverage (P0-E1)

`ReadCrossNodeRDMAEvidence` is a read-only, unmounted join of two P0-D2
opaque handles for one explicitly selected directional endpoint pair.
The caller independently authorizes both complete host reports and
provides the expected source/destination scope, local HCA name, port
number, node GUID, a measurement interval and a verified common time
basis. The current contract is deliberately intra-tenant,
intra-provider and intra-cluster, requiring different Host IDs and
different Node UIDs. Endpoint identifiers must match their own original
report exactly; the same HCA name or GUID on different reports does
not establish that they refer to the same physical adapter or link.

The function performs fresh P0-D2 reads on **both** endpoints and
keeps the original evidence IDs and report bytes. The selected source
`port_xmit_data` and destination `port_rcv_data` must both contain
`OBSERVED_DELTA` in bytes, including valid explicit zero. Missing,
unsupported, saturated, overflowed, or discontinuous counters cannot
satisfy the join. Each counter has its own read-time bounds (not the
enclosing topology or full frame timestamps).

Given a caller-provided nonnegative clock-offset bound `u` for each
reader relative to the measurement interval's common clock:

```text
coverage.start = max(source.before_read_finished, destination.before_read_finished) + u
coverage.end   = min(source.after_read_started,   destination.after_read_started)   - u
```

Require a nonempty supplied measurement interval entirely contained in
that coverage. Zero clock uncertainty is valid only if independently
justified; the function cannot verify clock synchronization. Shrinking
the read-time intervals is conservative timestamp alignment, not a
statement about when the hardware updated its counters.

The resulting `ccp.network.rdma-cross-node.v1` envelope retains the
requested measurement interval, conservative coverage, declared clock
uncertainty, two separately scoped D2 reports with exact counter
references, final check time and the earliest exclusive validity
deadline. Both original deadlines bound the read attempt, and any
shortened source recheck deadline also caps the destination read. No
partial output on any mismatched scope/endpoint, invalid counter/window,
failed recheck, timeout or cancellation.

This checks **measurement-window coverage only**. The caller's
interval does not demonstrate that a benchmark actually ran. Raw
increments remain tied to their own sampling spans, not the coverage
intersection; subtracting Tx/Rx, calculating packet loss, attributing
traffic to a benchmark, or inferring measured bandwidth, path
adjacency or bottlenecks is not justified. No active network probe,
benchmark execution, vendor/clock attestation, scheduler, exporter,
persistent store, or cross-cluster support is introduced. Actual
controlled two-node/collective measurements, independently provisioned
endpoints, clock validation, and switch/transport/workload evidence
remain necessary for performance conclusions.

## Pinned serial transfer measurement artifact (P0-E2)

`ReadCrossNodeRDMABenchmark` adds a bounded normalized measurement input
to the P0-E1 window-coverage contract. This is **not** a vendor benchmark
parser, active probe, or benchmark orchestrator. A trusted runner/adapter
must preserve all completed transfers for one serial, directional,
point-to-point run and independently authenticate a run manifest binding
the raw artifact SHA-256 (lowercase hex), run ID, tool/version,
both exact endpoint scopes/HCA/port/GUIDs, actual measurement interval
and verified clock uncertainty. The function does not authenticate that
manifest or the runner; neither a hash nor a timestamp proves execution.

The v1 artifact is unquoted LF-terminated CSV, at most 1 MiB and
4096 records (512 bytes per record), with the exact header:

```text
run_id,sequence,started_at,finished_at,payload_bytes,status
```

Each row uses the expected run ID, contiguous decimal sequence starting
at 1, canonical UTC RFC3339Nano timestamps, a positive unsigned decimal
payload byte count, and exactly `completed`. Reject incomplete, failed,
duplicate, reordered, overlapping, noncanonical, malformed, overflowing,
or otherwise inconsistent records. First start and last finish must equal
the independent manifest interval (at most 30 s); idle gaps remain in
the wall-clock denominator. No parallel transfers or partial-run
acceptance. The raw bytes must match the independently expected hash
before any liveness read.

After verifying the artifact, require a fresh P0-E1 coverage join for
the same exact interval and endpoint mapping. On success, the
`ccp.network.rdma-benchmark.v1` envelope includes the original normalized
artifact (base64 in JSON), its hash, run and tool identity, exact decimal
total payload bytes, completed-transfer count, wall nanoseconds, approximate
payload bytes/sec (total completed payload divided by full wall duration),
and the original two scoped port reports, coverage and exclusive expiry.
On any error return no successful bundle. The rate comes only from the
run records, not from subtracting or interpreting port counters.

This intentionally narrow measurement contract cannot accept a general
collective, concurrent transfers, failed runs or longer runs beyond the
short original observation lifetime. No bandwidth capacity, line-rate,
counter-to-workload attribution, congestion, loss, benchmark correctness,
or hardware readiness claim follows from a verified normalized artifact.
Real independently authenticated source artifacts, controlled benchmark
runner integration (including MetaX/other hardware), physical path mapping,
and actual lab measurements remain prerequisites.

## Native perftest RDMA write bandwidth report (P0-E3)

The [linux-rdma/perftest source](https://github.com/linux-rdma/perftest/tree/67ce315d15de2574cc60198303adc0156ceff3e0)
was inspected at commit `67ce315d15de2574cc60198303adc0156ceff3e0`,
specifically `src/perftest_parameters.h` (result format),
`src/perftest_parameters.c` (bandwidth and message-rate computation),
and `src/write_bw.c` (result emission). Unlike E2's serial
transfer artifact, the native `ib_write_bw` report is aggregate data:
there are no per-operation wall-clock timestamps. Never convert it into
invented E2 rows.

A separately authorized lab operator/runner may use the narrow
`rc-single-qp-iterations-host-memory-no-peak` profile. Select the two
actual HCA names, IB ports and (where relevant) GID indices based on
independently provisioned endpoints. Example commands, with site-specific
values substituted, after obtaining explicit authorization for the test:

```sh
# Destination (server), then source (client). Capture stdout and stderr
# separately and require both processes to exit successfully.
LC_ALL=C ib_write_bw -d "${DST_HCA:?}" -i "${DST_PORT:?}" -c RC -q 1 -s 65536 -n 5000 -N --report_gbits
LC_ALL=C ib_write_bw -d "${SRC_HCA:?}" -i "${SRC_PORT:?}" -c RC -q 1 -s 65536 -n 5000 -N --report_gbits "${SERVER_ADDR:?}"
```

Add correct, independently established site-specific GID/connection settings
where needed; record exact argv, executable/version provenance, successful
exits on both endpoints, local/remote endpoint mapping and measurement clock
bounds. Do not run in duration, infinite, bidirectional, dual-port, all-size,
multi-QP, GPU-memory, warmup or alternate reporting modes. This is only a
CPU-memory RDMA write microbenchmark; it is not a GPU collective or proof of
GPUDirect. The measurement interval on the shared independent clock must
bracket the full measured run and fit E1's short validity window.

`ExtractPerftestWriteBWReport` takes the complete bounded client stdout
(at most 64 KiB) and copies only the exact terminal four-line native
report block (separator, header, one data row, separator; LF terminated).
This excludes setup/connection metadata such as addresses and remote keys.
Multiple tables, extra trailing output, missing delimiters and unsupported
units fail closed. Extraction is **not** exit-status or numeric validation;
the trusted runner independently checks these and authenticates the manifest
with the exact extracted block SHA-256.

`ReadCrossNodePerftestWriteBW` checks that manifest and the input report
match: the supported profile, both successful exits, run/tool/version,
exact endpoint mapping, message size (1 byte–8 MiB), iteration count
(100–2^32), explicit unit (`Gb/sec` or `MiB/sec` only),
hash, five columns, fixed decimal precision, zero peak (-N), and
positive average. Its average and message-rate columns must be mutually
consistent within the two printed rounding intervals. The reader then
requires a fresh E1 coverage join for the same endpoint pair and interval.
The `ccp.network.perftest-write-bw.v1` result preserves the exact extracted
bytes, original unit and reported average, converted bytes/sec, reported
message rate, and conditional payload bytes (message size times iterations)
with both original port observations. The reported bandwidth uses the tool's
own timing; it is not an independently recomputed wall-time rate. Neither
counter increments nor calculated payload establish wire bytes, packet loss,
link utilization, RDMA path adjacency, GPU readiness or traffic attribution.

The parser accepts synthetic fixtures matching the upstream format for
software tests only. No runner, tool execution, hardware identity attestation
or production deployment is introduced. A real independently authenticated
two-node artifact and clock/endpoint provisioning are still acceptance gates.

# Native GPU observation v0

## Scope

`internal/gpuobservation.CollectNvidiaSMI` is a read-only local NVIDIA CLI adapter, not a GPU registry, scheduler authority, or signed health/occupancy source. It uses the fixed query `--query-gpu=uuid,memory.total,memory.used --format=csv,noheader,nounits`. See [NVIDIA documentation](https://docs.nvidia.com/deploy/nvidia-smi/).

The executable path must come from trusted local deployment configuration. Deployment must independently establish executable integrity, host visibility and process isolation. Collection is bounded by a five-second context, a one-second pipe wait delay, one MiB of output and 4096 observations. The collection interval is local wall-clock metadata, not an authenticated source timestamp. Invalid, duplicate, unsupported or partial/malformed observations yield no snapshot; an empty result is unknown, not zero physical capacity. Successful enumeration does not prove completeness (including container visibility restrictions or MIG configuration).

Memory usage alone does not establish FREE, RESERVED, ACTIVE, HEALTHY or UNHEALTHY. No raw observation is promoted into a verified inventory or allocation state.

## Verification gates

- CPU: parser regressions, fixed query arguments, failed commands, canceled context, oversized output and bounded writer. Shell fixtures are not NVIDIA execution evidence.
- Real host: capture driver version, trusted executable identity, GPU UUID and memory metrics against an independently identified Node UID; compare with driver-native observations and record discrepancies, including restricted visibility and MIG.
- Before signing: bind trusted node identity, scope, source revision and validity interval; independently collect PodResources and DRA assignments, authoritative reservations and native device health; reject ambiguity.
- Before capacity authorization: satisfy the existing inventory/alias/state/host evidence contracts and independent revision fences. No new persistent UUID store or parallel capacity model.

No deployment mount, API endpoint, GPU rental or scheduler changes are included. The direct NVML health collector remains a separate follow-up.

## PodResources observation boundary

`CollectPodResources` accepts a node-local List reader interface and normalizes successful responses into positive device-plugin assignments and DRA claim references. The normalized observation contract is distinct from the official protobuf wire types. See [Kubernetes device plugin monitoring](https://kubernetes.io/docs/concepts/extend-kubernetes/compute-storage-net/device-plugins/#monitoring-device-plugin-resources).

- Preserve the exact opaque device ID, resource name and Pod namespace/name/container; never infer GPU UUID from the device ID.
- Preserve distinct owners of the same ID (including possible sharing); reject duplicate exact plugin assignments and duplicate Pod/container identities. Deduplicate claim references per container without interpreting them as devices.
- Bound traversal to 65536 records and identifiers to 253 bytes. Fail closed on malformed observations or failed/missing responses; a valid empty response is not proof of release or free capacity.
- Pass a five-second context deadline to the reader. The Linux v1 reader enforces the same budget, or an earlier caller deadline, and limits incoming gRPC messages to 4 MiB before projection.
- Pod names are not Pod UIDs. Claim names are not claim UIDs. The current narrow projection does not resolve DRA devices, Pod-level allocations, MIG, resource sharing, or actual usage. Only device-plugin assignments and DRA claim references are projected. CPU, memory, NUMA, per-claim DRA/CDI IDs and newer Pod-level allocations are outside this narrow observation contract; treat the result as positive evidence, never complete occupancy.
- The production adapter must pin node identity, independently resolve Pod/Claim UIDs and the plugin/DRA mapping, and retain observations and revisions for reconciliation with control-plane reservations. No capacity or occupancy signature is issued here.

CPU tests exercise the normalized boundary using an injected reader. The Linux transport additionally uses an actual temporary Unix socket and a server registered with the Kubernetes v1 protobuf API in tests. Those tests do not use the kubelet or NVIDIA driver.

## Linux local socket dialer

`DialPodResourcesSocket` is a Linux-only connection primitive shared by the official PodResources v1 gRPC client. It requires a configured clean absolute filesystem socket path, checks the kernel-reported peer UID and positive PID with SO_PEERCRED, compares endpoint file identity before and after connection, and bounds the dial context to five seconds. Rejected connections are closed. The deployment must protect parent directories and mount/user namespaces; endpoint rechecking does not eliminate all path races, and a matching UID does not authenticate the kubelet process or Kubernetes Node UID. This primitive does not perform gRPC, protobuf decoding, RPC deadlines or message-size limits. No host mount is added.

Local isolated Linux validation (Go 1.23.2): test-first RED failed to compile because the dialer was missing; after implementation, both real Unix-socket tests passed under `go test -race`, and `go vet` passed. These are not real kubelet or full repository validation. Repository Go 1.27.4 hosted CI remains required.

## Linux PodResources v1 gRPC reader

`NewPodResourcesGRPCReader` takes a deployment-controlled absolute Unix socket
path and expected Linux peer UID. It uses the Kubernetes 1.34 generated API
(`k8s.io/kubelet v0.34.13`, `grpc-go v1.85.0`).
Each observation owns and closes its gRPC connection, so a later observation
validates a recreated socket afresh. There is no TCP, proxy, TCP-based TLS
tunnel, background polling, or actuation. Only the node-local `List` RPC is
issued. Context cancellation and deadlines propagate; gRPC status codes
distinguish unavailable service, message/record limits, and malformed
projections. As before, duplicate or malformed normalized records yield no
snapshot, and an empty successful response does not indicate FREE.

Real kubelet and device acceptance remain separate. Deployments need a trusted
directory and mount; when containerizing, use the PodResources directory rather
than a single mounted socket inode so that restarts remain observable. The
dialer also requires a positive peer PID; if Linux hides the kubelet PID from
the caller's nested PID namespace, the connection is rejected. No production
process, privileged mount, or namespace change is introduced here.

The existing disposable Kubernetes 1.34 Kind smoke runs
`TestLiveKubeletPodResourcesV1` inside the newly created node, reading the actual
kubelet socket. It checks that the response contains the known Ready
`kube-system` kube-proxy Pod and its container; it fails if the test is skipped.
No GPU, device-plugin assignment, DRA allocation, or Node UID binding is
established by that CPU-only kubelet check.

The same smoke also checks a positive DRA reference on the real kubelet
socket. It reuses the existing workload with the simulated example driver
and compares the observed namespace, Pod, container and generated claim name
with the Kubernetes API. The kubelet reference does not prove a claim UID,
physical GPU mapping, device release, or free capacity.

### Scoped Node reference reader (not mounted in Console)

The opt-in reader binds one project/tenant to one namespace, a pinned
Kubernetes HTTPS origin and CA, and a named Node with a pinned UID. Supply a
dedicated service-account credential with core/v1 `get` on that Node
(`resourceNames`) and `list` on Pods in the one namespace. No cluster-wide Pod
or Node list permission is needed by this reader.

Run collection alongside the kubelet for the bound Node. The operator must
bind that local socket to the same cluster and Node; PodResources v1 does not
attest its cluster or Node identity. Do not mount this reader in a Console
route until the caller can supply the independently authorized server-side
project grant and enforce that deployment boundary. The reader returns only
matched positive reference counts; empty, denied, or inconsistent reads
produce no counts. No outcome grants capacity or proves a GPU is free.

## DCGM telemetry semantic candidate (offline, not mounted)

`NormalizeDCGMWholeGPU` supports selected default fields from the exact
[4.8.4 collector list](https://github.com/NVIDIA/dcgm-exporter/blob/4.8.4/etc/default-counters.csv)
and [4.9.0 collector list](https://github.com/NVIDIA/dcgm-exporter/blob/4.9.0/etc/default-counters.csv);
see the [4.9.0 release](https://github.com/NVIDIA/dcgm-exporter/releases/tag/4.9.0).
The tagged source lists, not a prefix, version range or guessed unit,
define the supported name/type mapping.

The trusted caller must authenticate the collector, exact exporter version,
observation time, device UUID and unattributed whole-GPU scope. MIG,
per-pod, vGPU and per-link samples are outside the contract; a parent GPU
UUID alone cannot determine scope. The selected samples are already parsed,
not raw exposition. Unknown field names and mixed old/new contracts fail
closed. The legacy driver-version label and the renamed 4.9.0 label are
accepted only for their respective versions; absence remains absent.

The schema `ccp-gpu-dcgm-normalized-v1` preserves raw metric name, kind,
decimal token, collector identity/version, device UUID and observation time.
Canonical values are exact decimal strings:

- GPU activity: percent / 100 -> ratio, bounded to [0,1] for whole GPUs.
- Framebuffer used: MiB * 1048576 -> bytes; total bytes is explicit only
  in the supported 4.9.0 contract, never reconstructed from free/used.
- SM and memory clock: MHz * 1000000 -> hertz, as separate metrics.
- GPU temperature and board power: Celsius and watts.
- Cumulative energy: mJ / 1000 -> joules (counter, never added per scrape).
- Aggregate NVLink throughput: MB/s * 1000000 -> bytes/s (gauge).

No float rounding is used. Decimal/exponent length is bounded, memory and
clock outputs must be integral signed-64-bit values, and inconsistent used
and total values are rejected. Negative/nonfinite values, duplicates, stale
or future observations and unknown versions produce no partial result.
Raw values at or above DCGM's documented FP64 blank threshold (2^47) are
conservatively rejected, including the larger INT64 sentinel range; unusually
large legitimate counters may be unsupported by this candidate.
Missing metrics are absent, not zero. A replay yields the same observation,
not an accumulated energy charge. No availability, hard isolation, health,
billing, scheduling or release authority is inferred.

The exact-source Go workflow requires the CPU-only normalization tests.
Real exporter scrape parsing, metadata authentication, counter-reset/rate
derivation, AMD/Intel/other vendor adapters and physical GPU verification
remain separate. No network collector, API, database schema, role or deployment
is introduced.

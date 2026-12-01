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

No new dependency, deployment mount, API endpoint, GPU rental or scheduler changes are included. The direct NVML health collector and production PodResources transport remain separate follow-ups.

## PodResources observation boundary

`CollectPodResources` accepts a node-local List reader interface and normalizes successful responses into positive device-plugin assignments and DRA claim references. It is not a generated kubelet protobuf client. See [Kubernetes device plugin monitoring](https://kubernetes.io/docs/concepts/extend-kubernetes/compute-storage-net/device-plugins/#monitoring-device-plugin-resources).

- Preserve the exact opaque device ID, resource name and Pod namespace/name/container; never infer GPU UUID from the device ID.
- Preserve distinct owners of the same ID (including possible sharing); reject duplicate exact plugin assignments and duplicate Pod/container identities. Deduplicate claim references per container without interpreting them as devices.
- Bound traversal to 65536 records and identifiers to 253 bytes. Fail closed on malformed observations or failed/missing responses; a valid empty response is not proof of release or free capacity.
- Pass a five-second context deadline to the reader. The concrete transport must enforce it and apply a receive-message size limit before decoding.
- Pod names are not Pod UIDs. Claim names are not claim UIDs. The current narrow projection does not resolve DRA devices, Pod-level allocations, MIG, resource sharing, or actual usage. The future transport must not silently discard unsupported allocation data.
- The production adapter must pin node identity, independently resolve Pod/Claim UIDs and the plugin/DRA mapping, and retain observations and revisions for reconciliation with control-plane reservations. No capacity or occupancy signature is issued here.

CPU tests exercise the normalized boundary using an injected reader, not an actual kubelet socket or NVIDIA driver. Transport and hardware acceptance remain pending.

## Linux local socket dialer

`DialPodResourcesSocket` is a Linux-only connection primitive for the future official PodResources v1 gRPC client. It requires a configured clean absolute filesystem socket path, checks the kernel-reported peer UID and positive PID with SO_PEERCRED, compares endpoint file identity before and after connection, and bounds the dial context to five seconds. Rejected connections are closed. The deployment must protect parent directories and mount/user namespaces; endpoint rechecking does not eliminate all path races, and a matching UID does not authenticate the kubelet process or Kubernetes Node UID. This primitive does not perform gRPC, protobuf decoding, RPC deadlines or message-size limits. No host mount is added.

Local isolated Linux validation (Go 1.23.2): test-first RED failed to compile because the dialer was missing; after implementation, both real Unix-socket tests passed under `go test -race`, and `go vet` passed. These are not real kubelet or full repository validation. Repository Go 1.27.4 hosted CI remains required.

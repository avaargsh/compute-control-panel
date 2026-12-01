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

No new dependency, deployment mount, API endpoint, GPU rental or scheduler changes are included. The native API/health and PodResources adapters remain separate follow-ups.

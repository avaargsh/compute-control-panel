# Native NVML probe (optional, read-only)

This helper is a one-shot raw observation source. Build from the repository
root or the verified extracted candidate bundle root on a trusted NVIDIA host
with a C compiler, official NVML header and driver-compatible library. The
bundle includes this guide and `main.c`, not NVIDIA development files, a
prebuilt helper or test fixtures. For example:

    cc -std=c11 -Wall -Wextra -I /trusted/nvidia/include \
      native/nvml_probe/main.c -L /trusted/nvidia/lib -lnvidia-ml \
      -o /trusted/bin/ccp-nvml-probe

Configure the Go collector with the clean absolute executable path; the
operator establishes binary/library integrity, host visibility and Node UID.
The seven CSV columns are GPU UUID, total bytes, used bytes, temperature Celsius,
volatile uncorrected ECC count, GPU utilization percent and memory activity percent.
The last two come from a single `nvmlDeviceGetUtilizationRates` query: the GPU
percentage describes kernel execution activity in the driver's sampling period;
the memory percentage describes device-memory read/write activity, **not**
framebuffer used/total bytes or bandwidth. A measured zero is distinct from
unavailable. Only explicit NOT_SUPPORTED produces N/A for optional readings;
the utilization pair is either both percentages in 0–100 or both N/A. Any other
error rejects the complete snapshot, even after earlier devices were read.
Rebuild the helper from this exact candidate source: the former five-column
helper is rejected rather than silently treating missing utilization as zero or
unsupported. The existing JSON observation schemas gain two nullable fields,
`GPUUtilizationPercent` and `MemoryActivityPercent`, in each NVML device record.
No capacity, health classification, allocation, release, MIG or signed
evidence is established. Empty output is not FREE.

Source-checkout-only CPU test: run bash native/nvml_probe/test_fixture.sh. Its private test header
and fake driver are not NVIDIA's header or library and must never be used
for physical observations. Before hardware acceptance, compile against the
official header/library and compare UUID and memory with the existing SMI
adapter on the same device, recording driver version and visibility. See
https://docs.nvidia.com/deploy/nvml-api/latest/api/group__nvmlDeviceQueries.html.

## Physical NVIDIA host acceptance (operator-run, opt-in)

Run only on a separately authorized GPU host with a trusted driver and
official NVML development files. This is read-only and does not install a
driver, change GPU settings, allocate a device or submit a workload.

Before running:

- Check out the exact reviewed candidate and record its full Git SHA and
  whether the working tree is clean, or verify the candidate archive's
  SHA256SUMS and BUILD-INFO.txt as documented in its root README. Record the
  installed Go SDK (source-checkout test only), driver
  version, official header/library provenance, executable hashes, and GPU
  visibility (including MIG configuration). Record the independently
  verified Kubernetes Node UID if this host belongs to a cluster.
- Build the helper as shown above, using the official header and driver-
  compatible library, never the CPU fixture header or fake NVML implementation.
- Establish the expected physical GPU UUID set from an independently
  maintained host inventory. Do not derive it from either collector being
  compared. Restricted visibility or an incomplete inventory is not a PASS.

For the source-checkout test, from the exact checkout root with the installed
SDK matching go.mod:

```bash
set -euo pipefail
export GOTOOLCHAIN=local
export CCP_NVML_HARDWARE=1
export CCP_NVML_PROBE=/trusted/bin/ccp-nvml-probe
export CCP_NVIDIA_SMI=/usr/bin/nvidia-smi
# Set CCP_EXPECTED_GPU_UUIDS to the independently recorded, space-separated UUIDs.
: "${CCP_EXPECTED_GPU_UUIDS:?set the independent physical GPU inventory}"
export CCP_EXPECTED_GPU_UUIDS
umask 077
log="$(mktemp)"
go test -race -count=1 -v -run '^TestNVMLHardwareComparison$' \
  ./internal/gpuobservation | tee "$log"
grep -Eq '^--- PASS: TestNVMLHardwareComparison ' "$log"
if grep -F -- '--- SKIP:' "$log"; then exit 1; fi
printf 'Physical comparison log: %s\n' "$log"
```

Replace executable paths only with independently verified, trusted absolute
paths. Record the test exit status, exact source SHA, environment metadata
and private raw log together. Do not publish host identifiers or sensitive
inventory data without authorization. A missing prerequisite, empty or
duplicate device set, mismatched UUID or total memory, skipped test, or
collector error leaves acceptance unproven. The comparison allows one MiB
of total-memory rounding; usage and activity can change between readings.
Utilization is a single NVML sample, not a time series or a cross-validated
SMI metric; the comparison still checks UUIDs and total memory only.

For a built or unpacked candidate, the same comparison is also available
without the Go SDK at runtime (the official native helper is still required).
With the independently established environment above, run:

```bash
umask 077
bin/compute-control-panel --observe-nvidia > observation.json
```

The command records build identity and both raw snapshots as
`ccp.nvidia-observation.v1`, only after successful cross-check. It never
listens, reads Kubernetes/DB credentials or signs the observation. A missing
configuration or failed comparison exits nonzero with no JSON report.
Inspect the exit status before using the file: shell redirection may create
an empty file on failure. Keep it private. A report is not an attestation
that the executables used the real driver.

For easier operator review of an independently verified extracted bundle,
use the optional private host receipt described in the bundle's root README:
`scripts/save-gpu-observation.sh --observe-nvidia --host-evidence OUTPUT`.
It records the comparison, source identity, executable fingerprints and a
separate SMI driver/MIG sample without a Go SDK. Retain the independent archive
verification and official header/library provenance; the receipt does not
attest a physical host or supply a hardware acceptance verdict.

A successful comparison establishes matching observed physical UUIDs and
total memory under the recorded visibility. It is not a signed inventory,
a device health or FREE classification, a complete MIG inventory, a
Pod/Workload assignment, a release proof, or a production-readiness verdict.
Keep those as independent acceptance gates.

For a fresh, human-readable private report, use
`bin/compute-control-panel --observe-nvidia --html > observation.html`
(or the Node-bound variant with the required Node credentials), after
`umask 077`. Open the output locally in a browser; the compact device index
links each observed UUID to its detailed readings. It has no server,
scripts or remote assets, is not real-time, and cannot establish capacity
or physical acceptance. The default JSON output remains unchanged.

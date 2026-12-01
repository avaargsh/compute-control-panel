# Native NVML probe (optional, read-only)

This helper is a one-shot raw observation source. Build on a trusted NVIDIA
development host with the official NVML header and driver-compatible library.
For example:

    cc -std=c11 -Wall -Wextra -I /trusted/nvidia/include \
      native/nvml_probe/main.c -L /trusted/nvidia/lib -lnvidia-ml \
      -o /trusted/bin/ccp-nvml-probe

Configure the Go collector with the clean absolute executable path; the
operator establishes binary/library integrity, host visibility and Node UID.
The five CSV columns are GPU UUID, total bytes, used bytes, temperature Celsius,
and volatile uncorrected ECC count. Only explicit NOT_SUPPORTED produces N/A
for the last two fields. Any other error rejects the complete snapshot.
No capacity, health classification, allocation, release, MIG or signed
evidence is established. Empty output is not FREE.

CPU test: run bash native/nvml_probe/test_fixture.sh. Its private test header
and fake driver are not NVIDIA's header or library and must never be used
for physical observations. Before hardware acceptance, compile against the
official header/library and compare UUID and memory with the existing SMI
adapter on the same device, recording driver version and visibility. See
https://docs.nvidia.com/deploy/nvml-api/latest/api/group__nvmlDeviceQueries.html.

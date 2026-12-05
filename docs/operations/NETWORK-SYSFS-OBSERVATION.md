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

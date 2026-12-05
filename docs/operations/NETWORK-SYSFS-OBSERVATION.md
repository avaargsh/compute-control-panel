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

package observation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// GPUDeviceRoute is an independently provisioned mapping from a native GPU
// identity to a local PCI function and expected vendor/device identifiers.
// The PCI observations corroborate the function, not its physical identity.
type GPUDeviceRoute struct {
	DeviceID, BDF, Vendor, Device string
}

// HostNetworkRoute is trusted, operator-configured in-process input only.
// The caller must independently establish that SysfsRoot belongs to Scope
// (including namespace visibility), authorize the consumer and verify the
// native device mapping. Neither the root path nor scope is a credential.
type HostNetworkRoute struct {
	Scope     hostidentity.ObservationScope
	SysfsRoot string
	GPUs      []GPUDeviceRoute
}

type ObservedGPUDevice struct {
	DeviceID string
	PCI      NetworkPCI
	Vendor   string
	Device   string
	Class    string
}

type NUMARelation string

const (
	NUMASame      NUMARelation = "SAME_REPORTED_NUMA"
	NUMADifferent NUMARelation = "DIFFERENT_REPORTED_NUMA"
	NUMAUnknown   NUMARelation = "UNKNOWN_REPORTED_NUMA"
)

// GPUNetworkNUMARelation refers to one distinct direct PCI function, even
// when several NICs and RDMA devices refer to it. It is not a latency,
// PCIe-switch, P2P, GPUDirect, link-capacity or scheduling assertion.
type GPUNetworkNUMARelation struct {
	GPUDeviceID string
	NetworkBDF  string
	Relation    NUMARelation
}

// HostNetworkObservation is an unmounted, in-process read-side projection.
// Host liveness brackets, but does not authenticate, sysfs hardware facts.
type HostNetworkObservation struct {
	Scope     hostidentity.ObservationScope
	Network   NetworkSnapshot
	GPUs      []ObservedGPUDevice
	Relations []GPUNetworkNUMARelation
	ExpiresAt time.Time
}

var pciID = regexp.MustCompile(`^0x[0-9a-f]{4}$`)
var pciClass = regexp.MustCompile(`^0x[0-9a-f]{6}$`)

// ObserveHostNetworkTopology uses fresh existing HostLiveness receipts before
// and after one local network/GPU PCI collection. The caller must authorize
// and route both readers; clocks must have an independently verified time
// basis. No cached receipt, changed epoch, changed Node/Lease identity or
// extension of either receipt window is accepted. No allocation authority.
func ObserveHostNetworkTopology(ctx context.Context, route HostNetworkRoute,
	readLiveness func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error),
	maxWindow time.Duration,
) (HostNetworkObservation, error) {
	fail := func() (HostNetworkObservation, error) {
		return HostNetworkObservation{}, errors.New("unproven host network topology")
	}
	var out HostNetworkObservation
	expires, _, err := withHostNetworkLiveness(ctx, route, readLiveness, maxWindow, func(ctx context.Context, routes []GPUDeviceRoute) (time.Time, time.Time, error) {
		network, gpus, err := collectNetworkSysfs(ctx, route.SysfsRoot, routes)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		relations, err := relateGPUNetworkNUMA(network, gpus)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		out = HostNetworkObservation{Scope: route.Scope, Network: network, GPUs: gpus, Relations: relations}
		return network.StartedAt, network.FinishedAt, nil
	})
	if err != nil {
		return fail()
	}
	out.ExpiresAt = expires
	return out, nil
}

// Both topology and counter projections require an independently authorized,
// fresh liveness bracket. The collection never extends the initial receipt.
func withHostNetworkLiveness(ctx context.Context, route HostNetworkRoute,
	readLiveness func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error),
	maxWindow time.Duration,
	collect func(context.Context, []GPUDeviceRoute) (time.Time, time.Time, error),
) (time.Time, hostidentity.HostLivenessReceipt, error) {
	fail := func() (time.Time, hostidentity.HostLivenessReceipt, error) {
		return time.Time{}, hostidentity.HostLivenessReceipt{}, errors.New("unproven host network observation")
	}
	if ctx == nil || readLiveness == nil || !route.Scope.Valid() ||
		!filepath.IsAbs(route.SysfsRoot) || filepath.Clean(route.SysfsRoot) != route.SysfsRoot ||
		maxWindow <= 0 || maxWindow > 30*time.Second || len(route.GPUs) == 0 || len(route.GPUs) > 128 {
		return fail()
	}
	// Own a stable copy; never sort the caller's configured routes in place.
	routes := slices.Clone(route.GPUs)
	ids, bdfs := make(map[string]bool), make(map[string]bool)
	for _, g := range routes {
		if !networkName.MatchString(g.DeviceID) || g.DeviceID == "." || g.DeviceID == ".." ||
			!pciBDF.MatchString(g.BDF) || !pciID.MatchString(g.Vendor) || !pciID.MatchString(g.Device) ||
			ids[g.DeviceID] || bdfs[g.BDF] {
			return fail()
		}
		ids[g.DeviceID], bdfs[g.BDF] = true, true
	}
	slices.SortFunc(routes, func(a, b GPUDeviceRoute) int { return strings.Compare(a.DeviceID, b.DeviceID) })
	ctx, cancel := context.WithTimeout(ctx, maxWindow)
	defer cancel()
	if ctx.Err() != nil {
		return fail()
	}
	started := time.Now().UTC()
	first, err := readLiveness(ctx, route.Scope)
	if err != nil || ctx.Err() != nil {
		return fail()
	}
	firstAt, expires, ok := first.Window(route.Scope, time.Now().UTC())
	if !ok || firstAt.Before(started) {
		return fail()
	}
	expires = earlierNetworkTime(expires, started.Add(maxWindow))
	ctx, cancelFirst := context.WithDeadline(ctx, expires)
	defer cancelFirst()
	collectedAt, finishedAt, err := collect(ctx, routes)
	if err != nil || ctx.Err() != nil || collectedAt.Before(firstAt) || finishedAt.Before(collectedAt) {
		return fail()
	}
	afterStarted := time.Now().UTC()
	current, err := readLiveness(ctx, route.Scope)
	if err != nil || ctx.Err() != nil {
		return fail()
	}
	now := time.Now().UTC()
	currentAt, _, ok := current.Window(route.Scope, now)
	if !ok || currentAt.Before(afterStarted) || currentAt.Before(finishedAt) {
		return fail()
	}
	rechecked, ok := hostidentity.RecheckHostLivenessReceipt(route.Scope, first, current, now)
	if !ok {
		return fail()
	}
	_, validUntil, ok := rechecked.Window(route.Scope, now)
	expires = earlierNetworkTime(expires, validUntil)
	if !ok || !now.Before(expires) || ctx.Err() != nil {
		return fail()
	}
	return expires, rechecked, nil
}

func earlierNetworkTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// Read only explicitly provisioned functions, under the same sysfs root and
// initial PCI directory index as the network observations.
func (c *networkCollector) readGPUDevice(route GPUDeviceRoute) (ObservedGPUDevice, error) {
	fail := func() (ObservedGPUDevice, error) { return ObservedGPUDevice{}, errors.New("unproven GPU PCI function") }
	p := "bus/pci/devices/" + route.BDF
	info, err := c.directory(p)
	if err != nil || c.pci[networkFileID(info)] != route.BDF {
		return fail()
	}
	// Pin this directory for the attribute reads; a changed path at the end
	// invalidates the candidate, but cannot prove there were no transients.
	root, err := c.root.OpenRoot(p)
	if err != nil {
		return fail()
	}
	defer root.Close()
	pinned, err := root.Stat(".")
	if err != nil || !os.SameFile(info, pinned) {
		return fail()
	}
	reader := networkCollector{ctx: c.ctx, root: root}
	vendor, err := reader.read("vendor")
	if err != nil || vendor != route.Vendor {
		return fail()
	}
	device, err := reader.read("device")
	if err != nil || device != route.Device {
		return fail()
	}
	class, err := reader.read("class")
	// Restrict this adapter to standard display or processing accelerator
	// base classes. Classification alone is deliberately not device discovery.
	if err != nil || !pciClass.MatchString(class) ||
		(!strings.HasPrefix(class, "0x03") && !strings.HasPrefix(class, "0x12")) {
		return fail()
	}
	numa, err := reader.readNUMANode("numa_node")
	if err != nil {
		return fail()
	}
	current, err := c.directory(p)
	if err != nil || !os.SameFile(info, current) {
		return fail()
	}
	return ObservedGPUDevice{DeviceID: route.DeviceID, PCI: NetworkPCI{BDF: route.BDF, NUMANode: numa}, Vendor: vendor, Device: device, Class: class}, nil
}

func relateGPUNetworkNUMA(network NetworkSnapshot, gpus []ObservedGPUDevice) ([]GPUNetworkNUMARelation, error) {
	pcifunctions := make(map[string]*int)
	register := func(p *NetworkPCI) error {
		if p == nil {
			return nil
		}
		if prev, exists := pcifunctions[p.BDF]; exists && !equalNUMANode(prev, p.NUMANode) {
			return errors.New("conflicting NUMA observations for one PCI function")
		}
		pcifunctions[p.BDF] = p.NUMANode
		return nil
	}
	for _, nic := range network.Interfaces {
		if err := register(nic.PCI); err != nil {
			return nil, err
		}
	}
	for _, hca := range network.RDMADevices {
		if err := register(hca.PCI); err != nil {
			return nil, err
		}
	}
	bdfs := make([]string, 0, len(pcifunctions))
	for bdf := range pcifunctions {
		bdfs = append(bdfs, bdf)
	}
	slices.Sort(bdfs)
	out := make([]GPUNetworkNUMARelation, 0, len(gpus)*len(bdfs))
	for _, gpu := range gpus {
		if _, exists := pcifunctions[gpu.PCI.BDF]; exists {
			return nil, errors.New("GPU route conflicts with network PCI function")
		}
		for _, bdf := range bdfs {
			a, b := gpu.PCI.NUMANode, pcifunctions[bdf]
			relation := NUMAUnknown
			if a != nil && b != nil && *a >= 0 && *b >= 0 {
				if *a == *b {
					relation = NUMASame
				} else {
					relation = NUMADifferent
				}
			}
			out = append(out, GPUNetworkNUMARelation{GPUDeviceID: gpu.DeviceID, NetworkBDF: bdf, Relation: relation})
		}
	}
	return out, nil
}

func equalNUMANode(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

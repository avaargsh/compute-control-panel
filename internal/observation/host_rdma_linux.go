package observation

import (
	"context"
	"errors"
	"maps"
	"os"
	"reflect"
	"strconv"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// HostRDMAObservation binds one non-atomic local counter window to two
// matching topology observations and an existing host-liveness bracket.
// It is an unmounted read-side projection, not a host/device attestation,
// network capacity guarantee, or authorization to schedule workloads.
type HostRDMAObservation struct {
	Scope          hostidentity.ObservationScope
	TopologyBefore NetworkSnapshot
	Counters       RDMACounterWindow
	TopologyAfter  NetworkSnapshot
	GPUs           []ObservedGPUDevice
	Relations      []GPUNetworkNUMARelation
	ExpiresAt      time.Time
}

type hostRDMATopology struct {
	network    NetworkSnapshot
	gpus       []ObservedGPUDevice
	relations  []GPUNetworkNUMARelation
	identities map[string]sysfsFileID
}

// ObserveHostRDMACounters requires independently trusted route provisioning
// and authorized liveness readers, just like ObserveHostNetworkTopology.
// One opened sysfs root is used for all four local reads. Both topology
// endpoints must agree on observed directory identities and facts, and
// each must match the adjacent counter frame's HCA/port identity and link
// metadata. Visible topology change rejects the entire projection. The
// entire bracket (including receipt recheck) must fit maxWindow <= 30 s;
// neither the window nor a fresh second receipt can extend the first receipt.
func ObserveHostRDMACounters(ctx context.Context, route HostNetworkRoute,
	readLiveness func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error),
	interval, maxWindow time.Duration,
) (HostRDMAObservation, error) {
	observation, _, err := observeHostRDMACounters(ctx, route, readLiveness, interval, maxWindow)
	return observation, err
}

func observeHostRDMACounters(ctx context.Context, route HostNetworkRoute,
	readLiveness func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error),
	interval, maxWindow time.Duration,
) (HostRDMAObservation, hostidentity.HostLivenessReceipt, error) {
	fail := func() (HostRDMAObservation, hostidentity.HostLivenessReceipt, error) {
		return HostRDMAObservation{}, hostidentity.HostLivenessReceipt{}, errors.New("unproven host RDMA observation")
	}
	if interval < 100*time.Millisecond || interval >= maxWindow {
		return fail()
	}
	var out HostRDMAObservation
	expires, receipt, err := withHostNetworkLiveness(ctx, route, readLiveness, maxWindow, func(ctx context.Context, routes []GPUDeviceRoute) (time.Time, time.Time, error) {
		candidate, err := collectHostRDMAWindow(ctx, route.SysfsRoot, routes, interval)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		out = candidate
		return out.TopologyBefore.StartedAt, out.TopologyAfter.FinishedAt, nil
	})
	if err != nil {
		return fail()
	}
	out.Scope, out.ExpiresAt = route.Scope, expires
	return out, receipt, nil
}

func collectHostRDMAWindow(ctx context.Context, sysfsRoot string, routes []GPUDeviceRoute, interval time.Duration) (HostRDMAObservation, error) {
	root, err := os.OpenRoot(sysfsRoot)
	if err != nil {
		return HostRDMAObservation{}, err
	}
	defer root.Close()

	before, err := readHostRDMATopology(ctx, root, routes)
	if err != nil {
		return HostRDMAObservation{}, err
	}
	started := time.Now()
	a, err := readRDMACounterFrame(ctx, root)
	if err != nil {
		return HostRDMAObservation{}, err
	}
	if err := waitRDMAInterval(ctx, interval); err != nil {
		return HostRDMAObservation{}, err
	}
	b, err := readRDMACounterFrame(ctx, root)
	if err != nil {
		return HostRDMAObservation{}, err
	}
	ports, err := joinRDMACounterFrames(a, b)
	if err != nil {
		return HostRDMAObservation{}, err
	}
	window, err := finishRDMACounterWindow(ctx, started, interval, a.classPresent, ports)
	if err != nil {
		return HostRDMAObservation{}, err
	}
	after, err := readHostRDMATopology(ctx, root, routes)
	if err != nil {
		return HostRDMAObservation{}, err
	}
	if err := validateHostRDMAJoin(before, a, b, after); err != nil {
		return HostRDMAObservation{}, err
	}
	if window.StartedAt.Before(before.network.FinishedAt) || after.network.StartedAt.Before(window.FinishedAt) {
		return HostRDMAObservation{}, errors.New("invalid RDMA topology window")
	}
	if err := ctx.Err(); err != nil {
		return HostRDMAObservation{}, err
	}
	return HostRDMAObservation{
		TopologyBefore: before.network, TopologyAfter: after.network, Counters: window,
		GPUs: before.gpus, Relations: before.relations,
	}, nil
}

func readHostRDMATopology(ctx context.Context, root *os.Root, routes []GPUDeviceRoute) (hostRDMATopology, error) {
	ids := make(map[string]sysfsFileID)
	network, gpus, err := collectNetworkSysfsRoot(ctx, root, routes, ids)
	if err != nil {
		return hostRDMATopology{}, err
	}
	relations, err := relateGPUNetworkNUMA(network, gpus)
	if err != nil {
		return hostRDMATopology{}, err
	}
	return hostRDMATopology{network: network, gpus: gpus, relations: relations, identities: ids}, nil
}

func validateHostRDMAJoin(before hostRDMATopology, a, b rdmaCounterFrame, after hostRDMATopology) error {
	left, right := before.network, after.network
	// Compare every reported topology fact, ignoring only observation times.
	left.StartedAt, left.FinishedAt = time.Time{}, time.Time{}
	right.StartedAt, right.FinishedAt = time.Time{}, time.Time{}
	if !reflect.DeepEqual(left, right) || !reflect.DeepEqual(before.gpus, after.gpus) ||
		!maps.Equal(before.identities, after.identities) {
		return errors.New("observed host topology changed during RDMA window")
	}
	if !matchesHostRDMATopology(before, a) || !matchesHostRDMATopology(after, b) {
		return errors.New("RDMA counter frame does not match observed topology")
	}
	return nil
}

// The raw topology has deterministic HCA/port order, as does the counter
// frame. Match directory identity as well as names: a same-named replacement
// cannot silently inherit topology facts. No BDF or NUMA is guessed.
func matchesHostRDMATopology(t hostRDMATopology, frame rdmaCounterFrame) bool {
	if t.network.RDMAClassPresent != frame.classPresent || len(t.network.RDMADevices) != len(frame.hcas) {
		return false
	}
	n := 0
	for i, hca := range t.network.RDMADevices {
		base := "class/infiniband/" + hca.Name
		observed, exists := t.identities[base]
		if !exists || observed != frame.hcas[i].id || hca.Name != frame.hcas[i].name {
			return false
		}
		for _, port := range hca.Ports {
			if n >= len(frame.ports) {
				return false
			}
			p := frame.ports[n]
			n++
			id, exists := t.identities[base+"/ports/"+strconv.FormatUint(uint64(port.Number), 10)]
			if !exists || id != p.id || p.hca != hca.Name || p.port != port.Number || p.guid != frame.hcas[i].guid ||
				port.State != p.sample.State || port.PhysicalState != p.sample.PhysicalState ||
				port.LinkLayer != p.sample.LinkLayer || port.Rate != p.sample.Rate {
				return false
			}
		}
	}
	return n == len(frame.ports)
}

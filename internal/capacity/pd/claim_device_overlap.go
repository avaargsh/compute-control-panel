package pd

import (
	"sort"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

// ClaimDeviceCandidate joins scheduler and positive plugin references to one
// signed physical identity. It is NOT proof of device preparation, usage or
// availability. A plugin reference count is not a physical GPU count.
type ClaimDeviceCandidate struct {
	PhysicalUID, DeclaredState           string
	Scheduled, ConflictsWithDeclaredFree bool
	PluginReferences                     int
	Result                               string
}

// ClaimDeviceOverlap is deliberately restricted to one already-correlated
// Pod/Claim. Foreign owners are represented only as conflicts, not exposed.
// A plugin reference outside the scheduled set or alias inventory remains
// diagnostic; neither means additional allocated physical devices.
type ClaimDeviceOverlap struct {
	InventoryDigest, AliasDigest, NodeUID, PodUID, ClaimUID string
	Devices                                                 []ClaimDeviceCandidate
	UnmappedPluginReferences                                int
}

// ProjectClaimDeviceOverlap reuses the existing signature-verified alias and
// scheduler comparison. The caller must establish current authorized scope,
// the Claim NAME reference, and freshness of the exact scoped collector; this
// projection does not authenticate a kubelet or establish actual use.
func ProjectClaimDeviceOverlap(now time.Time, inventory VerifiedInventory, aliases VerifiedDeviceAliases, fence InventoryRevisionFence, nodeUID, namespace string,
	observed gpuobservation.CorrelatedObservation, scheduled []ScheduledDevice, scheduledAt time.Time, maxAge time.Duration,
) (ClaimDeviceOverlap, error) {
	fail := func() (ClaimDeviceOverlap, error) { return ClaimDeviceOverlap{}, ErrUnproven }
	if len(scheduled) == 0 || len(scheduled) > 128 {
		return fail()
	}
	first := scheduled[0]
	for _, d := range scheduled {
		if d.PodUID != first.PodUID || d.PodResourceVersion != first.PodResourceVersion || d.ClaimUID != first.ClaimUID || d.ClaimResourceVersion != first.ClaimResourceVersion {
			return fail()
		}
	}
	comparison, err := CompareScheduledPluginOccupancy(now, inventory, aliases, fence, nodeUID, namespace, observed, scheduled, scheduledAt, maxAge)
	if err != nil {
		return fail()
	}
	target := ""
	for _, p := range observed.Pods {
		if p.UID == first.PodUID {
			if p.ResourceVersion != first.PodResourceVersion || target != "" {
				return fail()
			}
			target = p.Name
		}
	}
	if target == "" {
		return fail()
	}
	total := 0
	for _, a := range observed.Snapshot.PluginAssignments {
		if a.Pod == target {
			total++
		}
	}
	out := ClaimDeviceOverlap{InventoryDigest: inventory.digest, AliasDigest: aliases.digest, NodeUID: nodeUID, PodUID: first.PodUID, ClaimUID: first.ClaimUID}
	byUID := make(map[string]ClaimDeviceCandidate, len(comparison.Expected))
	for _, expected := range comparison.Expected {
		byUID[expected.PhysicalUID] = ClaimDeviceCandidate{PhysicalUID: expected.PhysicalUID, DeclaredState: expected.DeclaredState, Scheduled: true, Result: expected.Result}
	}
	mapped := 0
	for _, device := range comparison.Observed.Devices {
		refs, conflict := 0, false
		for _, owner := range device.Owners {
			if owner.PodUID != first.PodUID {
				conflict = true
				continue
			}
			if owner.PodResourceVersion != first.PodResourceVersion {
				return fail()
			}
			refs++
		}
		c, scheduled := byUID[device.PhysicalUID]
		if refs == 0 && !scheduled {
			continue
		}
		mapped += refs
		if !scheduled {
			c = ClaimDeviceCandidate{PhysicalUID: device.PhysicalUID, DeclaredState: device.DeclaredState, Result: "PLUGIN_OUTSIDE_DRA_SET"}
			if conflict {
				c.Result = "OWNER_CONFLICT"
			}
		}
		c.PluginReferences = refs
		c.ConflictsWithDeclaredFree = device.ConflictsWithDeclaredFree
		byUID[device.PhysicalUID] = c
	}
	if mapped > total {
		return fail()
	}
	out.UnmappedPluginReferences = total - mapped
	for _, c := range byUID {
		out.Devices = append(out.Devices, c)
	}
	sort.Slice(out.Devices, func(i, j int) bool { return out.Devices[i].PhysicalUID < out.Devices[j].PhysicalUID })
	return out, nil
}

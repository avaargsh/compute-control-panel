package pd

import (
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

// ScheduledPluginDeviceComparison compares a scheduler-side device expectation
// with a positive plugin observation. NOT_OBSERVED is unknown, never released.
// A candidate match does not prove Claim UID ownership at the kubelet.
type ScheduledPluginDeviceComparison struct {
	PhysicalUID, ClaimUID, ExpectedPodUID, ExpectedPodResourceVersion string
	DeclaredState, Result                                             string
}

type ScheduledPluginComparison struct {
	Observed PluginOccupancyComparison
	Expected []ScheduledPluginDeviceComparison
}

// CompareScheduledPluginOccupancy consumes existing UID-pinned ScheduledDevice
// identities, not a new reservation store. The trusted caller must obtain the
// expectations and their observation time independently from the same scope,
// namespace, Node and current scheduler-side source; neither input authenticates
// itself. This compares owner candidates only, never authorizes capacity,
// admission, health, release, cost finality or DRA driver preparation.
func CompareScheduledPluginOccupancy(now time.Time, inventory VerifiedInventory, aliases VerifiedDeviceAliases, fence InventoryRevisionFence, nodeUID, namespace string, observed gpuobservation.CorrelatedObservation, scheduled []ScheduledDevice, scheduledObservedAt time.Time, maxAge time.Duration) (ScheduledPluginComparison, error) {
	fail := func() (ScheduledPluginComparison, error) { return ScheduledPluginComparison{}, ErrUnproven }
	if len(scheduled) == 0 || len(scheduled) > 128 || scheduledObservedAt.IsZero() || scheduledObservedAt.Before(aliases.observedAt) || scheduledObservedAt.After(now) || maxAge <= 0 || maxAge > 30*time.Second || !now.Before(scheduledObservedAt.Add(maxAge)) {
		return fail()
	}
	positive, err := ProjectPluginOccupancy(now, inventory, aliases, fence, nodeUID, namespace, observed, maxAge)
	if err != nil {
		return fail()
	}
	byAddress := make(map[deviceLocation]PhysicalGPU, len(inventory.devices))
	for _, g := range inventory.devices {
		byAddress[addressOf(g)] = g
	}
	owners := make(map[string][]ObservedPluginOwner, len(positive.Devices))
	for _, g := range positive.Devices {
		owners[g.PhysicalUID] = g.Owners
	}
	out := ScheduledPluginComparison{Observed: positive}
	seen := map[string]bool{}
	claimIdentity := map[string][3]string{}
	podRevision := map[string]string{}
	for _, c := range scheduled {
		for _, id := range []string{c.Driver, c.Pool, c.Device, c.ClaimUID, c.ClaimResourceVersion, c.PodUID, c.PodResourceVersion, c.NodeUID, c.SliceUID, c.SliceResourceVersion} {
			if !validID(id) || len(id) > 253 || strings.IndexFunc(id, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) != -1 {
				return fail()
			}
		}
		g, ok := byAddress[scheduledAddress(c)]
		if !ok || c.NodeUID != nodeUID || g.NodeUID != nodeUID || c.SliceUID != g.SliceUID || c.SliceResourceVersion != g.SliceResourceVersion || seen[g.PhysicalUID] {
			return fail()
		}
		identity := [3]string{c.ClaimResourceVersion, c.PodUID, c.PodResourceVersion}
		if previous, ok := claimIdentity[c.ClaimUID]; ok && previous != identity {
			return fail()
		}
		if previous, ok := podRevision[c.PodUID]; ok && previous != c.PodResourceVersion {
			return fail()
		}
		seen[g.PhysicalUID] = true
		claimIdentity[c.ClaimUID], podRevision[c.PodUID] = identity, c.PodResourceVersion
		result := "NOT_OBSERVED"
		for _, owner := range owners[g.PhysicalUID] {
			if owner.PodUID != c.PodUID {
				result = "OWNER_CONFLICT"
				break
			}
			if owner.PodResourceVersion != c.PodResourceVersion {
				result = "REVISION_MISMATCH"
			} else if result == "NOT_OBSERVED" {
				result = "MATCHED_CANDIDATE"
			}
		}
		out.Expected = append(out.Expected, ScheduledPluginDeviceComparison{PhysicalUID: g.PhysicalUID, ClaimUID: c.ClaimUID, ExpectedPodUID: c.PodUID, ExpectedPodResourceVersion: c.PodResourceVersion, DeclaredState: g.State, Result: result})
	}
	sort.Slice(out.Expected, func(i, j int) bool { return out.Expected[i].PhysicalUID < out.Expected[j].PhysicalUID })
	return out, nil
}

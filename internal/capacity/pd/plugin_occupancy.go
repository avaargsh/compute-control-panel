package pd

import (
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

// ObservedPluginOwner is an advisory, positive scoped assignment candidate.
type ObservedPluginOwner struct {
	Pod, PodUID, PodResourceVersion, Container string
}

type ObservedPluginDevice struct {
	PhysicalUID, DeclaredState string
	ConflictsWithDeclaredFree  bool
	Owners                     []ObservedPluginOwner
}

// PluginOccupancyComparison does not establish complete occupancy, health,
// historical identity, release or capacity. Missing devices remain unknown.
// DRA claim references are unresolved here, not additional physical GPUs.
type PluginOccupancyComparison struct {
	InventoryDigest, AliasDigest, NodeUID, Namespace     string
	Devices                                              []ObservedPluginDevice
	UnmappedPluginAssignments, UnresolvedClaimReferences int
}

// ProjectPluginOccupancy reuses the verified inventory and exact signed alias
// receipt. The caller must independently establish the scope, current revision
// fence, observation provenance, trusted Node identity and clock integrity.
// This read-only projection must not be used to grant or release reservations.
func ProjectPluginOccupancy(now time.Time, inventory VerifiedInventory, aliases VerifiedDeviceAliases, fence InventoryRevisionFence, nodeUID, namespace string, observed gpuobservation.CorrelatedObservation, maxAge time.Duration) (PluginOccupancyComparison, error) {
	fail := func() (PluginOccupancyComparison, error) { return PluginOccupancyComparison{}, ErrUnproven }
	valid := func(s string) bool {
		return validID(s) && len(s) <= 253 && strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) == -1
	}
	if _, err := ProjectInventoryHostCoverage(now, inventory, fence, nil); err != nil {
		return fail()
	}
	s := observed.Snapshot
	const limit = 65536
	if inventory.signerHash == "" || aliases.digest == "" || aliases.inventoryDigest != inventory.digest || aliases.inventorySignerHash != inventory.signerHash || len(aliases.aliases) != len(inventory.devices) || aliases.observedAt.IsZero() || now.Before(aliases.observedAt) || !now.Before(aliases.validUntil) || !valid(nodeUID) || !valid(namespace) || observed.NodeUID != nodeUID || observed.Namespace != namespace || maxAge <= 0 || maxAge > 30*time.Second || s.StartedAt.IsZero() || s.FinishedAt.IsZero() || s.StartedAt.Before(aliases.observedAt) || s.FinishedAt.Before(s.StartedAt) || s.FinishedAt.After(now) || !now.Before(s.StartedAt.Add(maxAge)) || len(observed.Pods) > limit || len(s.PluginAssignments) > limit || len(s.ClaimReferences) > limit-len(s.PluginAssignments) {
		return fail()
	}
	byAlias := map[[2]string]PhysicalGPU{}
	for i, a := range aliases.aliases {
		g := inventory.devices[i]
		if a.NodeUID != g.NodeUID || a.PhysicalUID != g.PhysicalUID {
			return fail()
		}
		if a.NodeUID != nodeUID {
			continue
		}
		k := [2]string{a.ResourceName, a.PluginDeviceID}
		if _, ok := byAlias[k]; ok {
			return fail()
		}
		byAlias[k] = g
	}
	if len(byAlias) == 0 {
		return fail()
	}
	pods := map[string]gpuobservation.PodIdentity{}
	uids := map[string]bool{}
	nodeName := ""
	for _, p := range observed.Pods {
		if p.Namespace != namespace || !valid(p.Name) || !valid(p.UID) || !valid(p.ResourceVersion) || !valid(p.NodeName) || p.Deleting || uids[p.UID] || (nodeName != "" && nodeName != p.NodeName) {
			return fail()
		}
		if _, ok := pods[p.Name]; ok {
			return fail()
		}
		nodeName = p.NodeName
		pods[p.Name] = p
		uids[p.UID] = true
	}
	usedPods := map[string]bool{}
	seen := map[gpuobservation.PluginAssignment]bool{}
	claims := map[gpuobservation.ClaimAssignment]bool{}
	devices := map[string]*ObservedPluginDevice{}
	out := PluginOccupancyComparison{InventoryDigest: inventory.digest, AliasDigest: aliases.digest, NodeUID: nodeUID, Namespace: namespace}
	for _, a := range s.PluginAssignments {
		p, ok := pods[a.Pod]
		if !ok || a.Namespace != namespace || !valid(a.Container) || !valid(a.ResourceName) || !valid(a.DeviceID) || seen[a] {
			return fail()
		}
		seen[a] = true
		usedPods[a.Pod] = true
		g, ok := byAlias[[2]string{a.ResourceName, a.DeviceID}]
		if !ok {
			out.UnmappedPluginAssignments++
			continue
		}
		d := devices[g.PhysicalUID]
		if d == nil {
			d = &ObservedPluginDevice{PhysicalUID: g.PhysicalUID, DeclaredState: g.State, ConflictsWithDeclaredFree: g.State == "FREE"}
			devices[g.PhysicalUID] = d
		}
		d.Owners = append(d.Owners, ObservedPluginOwner{Pod: p.Name, PodUID: p.UID, PodResourceVersion: p.ResourceVersion, Container: a.Container})
	}
	for _, a := range s.ClaimReferences {
		if _, ok := pods[a.Pod]; !ok || a.Namespace != namespace || a.ClaimNamespace != namespace || !valid(a.Container) || !valid(a.ClaimName) || claims[a] {
			return fail()
		}
		claims[a] = true
		usedPods[a.Pod] = true
		out.UnresolvedClaimReferences++
	}
	if len(usedPods) != len(pods) {
		return fail()
	}
	for _, d := range devices {
		sort.Slice(d.Owners, func(i, j int) bool {
			a, b := d.Owners[i], d.Owners[j]
			if a.Pod != b.Pod {
				return a.Pod < b.Pod
			}
			return a.Container < b.Container
		})
		out.Devices = append(out.Devices, *d)
	}
	sort.Slice(out.Devices, func(i, j int) bool { return out.Devices[i].PhysicalUID < out.Devices[j].PhysicalUID })
	return out, nil
}

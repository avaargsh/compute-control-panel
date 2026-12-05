package provider

import (
	"context"
	"reflect"
	"sort"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

// JobPluginNodeSource must be independently authorized and bound to the same
// actual cluster and Node. The kubelet endpoint is not discovered by a Pod,
// inventory signature or tenant request. Exactly one route per roster Node.
type JobPluginNodeSource struct {
	NodeName, NodeUID string
	Kubelet           gpuobservation.PodResourcesReader
}

// JobPluginPlacement is a strictly current, supported-roster observation.
// Candidate identities and reference counts are NOT physical usage, free
// capacity, health, full historical/future allocation or release evidence.
type JobPluginPlacement struct {
	Roster                                                        JobPluginRoster
	PoolFence                                                     pd.InventoryRevisionFence
	InventoryDigest                                               string
	Members                                                       []pd.PluginOnlyPodCandidates
	DistinctSignedDeviceCandidates, UnmappedPluginReferences      int
	ConflictingPhysicalCandidates, DeclaredFreeConflictCandidates []string
	ObservedFrom, ObservedThrough, ValidUntil                     time.Time
}

func pluginRosterSources(roster JobPluginRoster, sources []JobPluginNodeSource) ([]JobPluginNodeSource, bool) {
	expected := map[string]bool{}
	for _, m := range roster.Members {
		expected[m.NodeName] = true
	}
	if len(expected) == 0 || len(expected) != len(sources) {
		return nil, false
	}
	uid := map[string]bool{}
	out := append([]JobPluginNodeSource(nil), sources...)
	for _, src := range out {
		if !expected[src.NodeName] || uid[src.NodeUID] || src.Kubelet == nil ||
			!gpuobservation.ValidIdentityScope(src.NodeName, src.NodeUID, roster.Job.Namespace) {
			return nil, false
		}
		delete(expected, src.NodeName)
		uid[src.NodeUID] = true
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NodeName < out[j].NodeName })
	return out, len(expected) == 0
}

// CollectJobPluginPlacement brackets two independent rounds of scoped Node
// observations with two full Job rosters. The independently configured
// plugin-only signer, current fence, trusted Node routes, clocks, API and
// kubelet readers are caller obligations; no store authority is established.
// Sequential reads are not atomic. This does not mount a production endpoint.
func (r *KubernetesObservationReader) CollectJobPluginPlacement(ctx context.Context, q KubernetesJobQuery, resourceName string,
	inventory pd.VerifiedPluginOnlyInventory, fence pd.InventoryRevisionFence, sources []JobPluginNodeSource, maxWindow time.Duration) (JobPluginPlacement, error) {
	fail := func() (JobPluginPlacement, error) { return JobPluginPlacement{}, ErrInvalidPluginOnlyObservation }
	if r == nil || ctx == nil || ctx.Err() != nil || q.validate() != nil || !validPluginRosterResource(resourceName) ||
		maxWindow <= 0 || maxWindow > 30*time.Second || len(sources) == 0 || len(sources) > MaxJobPluginMembers ||
		fence.Scope.Tenant != q.TenantID || inventory.ContentDigest() == "" {
		return fail()
	}
	for _, d := range inventory.Devices() {
		if d.ResourceName != resourceName {
			return fail()
		}
	}
	ctx, cancel := context.WithTimeout(ctx, maxWindow)
	defer cancel()
	start := time.Now().UTC()
	if !inventory.ValidFor(start, fence) {
		return fail()
	}
	roster, err := r.ReadJobPluginRoster(ctx, q, resourceName)
	if err != nil || ctx.Err() != nil {
		return fail()
	}
	ordered, ok := pluginRosterSources(roster, sources)
	if !ok {
		return fail()
	}
	out := JobPluginPlacement{Roster: roster, PoolFence: fence, InventoryDigest: inventory.ContentDigest(), ObservedFrom: start, ValidUntil: start.Add(maxWindow)}
	if inventory.ValidUntil().Before(out.ValidUntil) {
		out.ValidUntil = inventory.ValidUntil()
	}
	first := map[string]gpuobservation.CorrelatedObservation{}
	for round := 0; round < 2; round++ {
		members := map[string]pd.PluginOnlyPodCandidates{}
		for _, src := range ordered {
			from := time.Now().UTC()
			obs, err := r.CollectScopedPodResources(ctx, src.Kubelet, src.NodeName, src.NodeUID, q.Namespace, maxWindow)
			now := time.Now().UTC()
			if err != nil || ctx.Err() != nil || obs.Namespace != q.Namespace || obs.NodeUID != src.NodeUID ||
				obs.Snapshot.StartedAt.Before(from) || obs.Snapshot.FinishedAt.Before(obs.Snapshot.StartedAt) || obs.Snapshot.FinishedAt.After(now) {
				return fail()
			}
			// Compare raw scoped references as well as candidate counts.
			// An unmapped native ID changing to another unmapped ID is drift.
			// Normalization already orders references and correlated Pods.
			stable := obs
			stable.Snapshot.StartedAt, stable.Snapshot.FinishedAt = time.Time{}, time.Time{}
			if round == 0 {
				first[src.NodeName] = stable
			} else if !reflect.DeepEqual(first[src.NodeName], stable) {
				return fail()
			}
			for _, m := range roster.Members {
				target := gpuobservation.PodIdentity{Namespace: q.Namespace, Name: m.Pod.Name, UID: m.Pod.UID, ResourceVersion: m.Pod.ResourceVersion, NodeName: m.NodeName}
				if m.NodeName != src.NodeName {
					for _, p := range obs.Pods {
						if p.UID == target.UID || p.Name == target.Name {
							return fail()
						}
					}
					continue
				}
				if !matchesPluginDemand(m, resourceName, obs) {
					return fail()
				}
				candidate, err := pd.ProjectPluginOnlyPodCandidates(now, inventory, fence, src.NodeUID, q.Namespace, target, obs, maxWindow)
				if err != nil || !now.Before(candidate.ValidUntil) {
					return fail()
				}
				members[m.Pod.UID] = candidate
				if candidate.ValidUntil.Before(out.ValidUntil) {
					out.ValidUntil = candidate.ValidUntil
				}
			}
		}
		if len(members) != len(roster.Members) {
			return fail()
		}
		for i, m := range roster.Members {
			p := members[m.Pod.UID]
			if round == 0 {
				out.Members = append(out.Members, p)
			} else {
				prior := out.Members[i]
				prior.ValidUntil, p.ValidUntil = time.Time{}, time.Time{}
				if !reflect.DeepEqual(prior, p) {
					return fail()
				}
			}
		}
	}
	after, err := r.ReadJobPluginRoster(ctx, q, resourceName)
	now := time.Now().UTC()
	if err != nil || ctx.Err() != nil || !reflect.DeepEqual(roster, after) || !now.Before(out.ValidUntil) || now.Before(start) {
		return fail()
	}
	out.ObservedThrough = now
	byUID, conflicts, declaredFree := map[string]string{}, map[string]bool{}, map[string]bool{}
	for i := range out.Members {
		p := &out.Members[i]
		p.ValidUntil = out.ValidUntil
		out.UnmappedPluginReferences += p.UnmappedPluginReferences
		for _, d := range p.Devices {
			if owner, ok := byUID[d.PhysicalUID]; ok && owner != p.PodUID {
				conflicts[d.PhysicalUID] = true
			}
			byUID[d.PhysicalUID] = p.PodUID
			if d.OwnerConflict {
				conflicts[d.PhysicalUID] = true
			}
			if d.ConflictsWithDeclaredFree {
				declaredFree[d.PhysicalUID] = true
			}
		}
	}
	out.DistinctSignedDeviceCandidates = len(byUID)
	for uid := range conflicts {
		out.ConflictingPhysicalCandidates = append(out.ConflictingPhysicalCandidates, uid)
	}
	for uid := range declaredFree {
		out.DeclaredFreeConflictCandidates = append(out.DeclaredFreeConflictCandidates, uid)
	}
	sort.Strings(out.ConflictingPhysicalCandidates)
	sort.Strings(out.DeclaredFreeConflictCandidates)
	return out, nil
}

// Exact positive reference coverage for the supported regular containers.
// A reference count matching the spec is not a physical device count.
func matchesPluginDemand(m JobPluginMember, resourceName string, obs gpuobservation.CorrelatedObservation) bool {
	demand := map[string]int{}
	for _, d := range m.Demand {
		demand[d.Container] = d.References
	}
	for _, a := range obs.Snapshot.PluginAssignments {
		if a.Pod != m.Pod.Name {
			continue
		}
		if a.ResourceName != resourceName || demand[a.Container] <= 0 {
			return false
		}
		demand[a.Container]--
	}
	for _, n := range demand {
		if n != 0 {
			return false
		}
	}
	return true
}

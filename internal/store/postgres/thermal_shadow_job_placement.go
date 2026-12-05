package postgres

import (
	"context"
	"database/sql"
	"reflect"
	"sort"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// ThermalShadowClaimSource contains independently authorized pins and the
// Node-local reader for one roster member. It is not a complete roster or
// a tenant supplied route. The caller must provision all sources against
// the same actual cluster and independently authorized Provider/Project.
type ThermalShadowClaimSource struct {
	Binding hostidentity.Binding
	Query   provider.DRAMultiSliceQuery
	Kubelet gpuobservation.PodResourcesReader
}

// ThermalShadowJobPlacementObservation covers the supported current direct
// batch Job's extant Pod roster (one generated DRA Claim per Pod). It is
// not full historical/future Allocation, plugin-device or physical coverage.
// Even an entirely matched roster cannot authorize admission or a refund.
type ThermalShadowJobPlacementObservation struct {
	Lineage                                          AllocationGPUCreateLineage
	Roster                                           provider.JobDRAClaimRoster
	FacilityID, TopologyRevision, DemandSHA256       string
	DeclarationExpired                               bool
	Members                                          []ThermalShadowPlacementObservation
	DeclaredHostsWithoutObservation, UndeclaredHosts []hostidentity.ObservationScope
	PodPluginReferenceCount                          int
	ObservedFrom, ObservedThrough, ValidUntil        time.Time
}

// CollectThermalShadowJobPlacement brackets two full rounds of the existing
// single-Claim reader with independently read Job/Pod rosters, hold and
// Allocation lineage. No write, new authority, or atomic external snapshot
// is implied. Mixed/unsupported direct-owned Pods fail closed.
func (r *Repository) CollectThermalShadowJobPlacement(ctx context.Context, s AllocationGPUReadScope, facility string,
	observer *sql.DB, leaseReader boundNodeLeaseReader, pins AllocationGPUCreatePinReader,
	reader *provider.KubernetesObservationReader, sources []ThermalShadowClaimSource, heartbeatAge, leaseAge, maxWindow time.Duration,
) (ThermalShadowJobPlacementObservation, error) {
	return r.collectThermalShadowJobPlacementWithDevices(ctx, s, facility, observer, leaseReader, pins, reader, sources, heartbeatAge, leaseAge, maxWindow, nil)
}

func (r *Repository) collectThermalShadowJobPlacementWithDevices(ctx context.Context, s AllocationGPUReadScope, facility string,
	observer *sql.DB, leaseReader boundNodeLeaseReader, pins AllocationGPUCreatePinReader,
	reader *provider.KubernetesObservationReader, sources []ThermalShadowClaimSource, heartbeatAge, leaseAge, maxWindow time.Duration, project thermalDeviceProjector,
) (ThermalShadowJobPlacementObservation, error) {
	if r == nil || r.db == nil || observer == nil || leaseReader == nil || pins == nil || reader == nil ||
		heartbeatAge <= 0 || leaseAge <= 0 {
		return ThermalShadowJobPlacementObservation{}, ErrThermalShadowPlacementUnproven
	}
	for _, src := range sources {
		if src.Kubelet == nil || !validHostSessionBinding(src.Binding) {
			return ThermalShadowJobPlacementObservation{}, ErrThermalShadowPlacementUnproven
		}
	}
	scope := observation.ThermalAllocationScope{TenantID: s.TenantID, ProjectID: s.ProjectID, WorkloadID: s.WorkloadID, AllocationID: s.AllocationID, ProviderID: s.ProviderID, PoolID: s.PoolID}
	return collectThermalShadowJobPlacement(ctx, s, facility, sources, maxWindow,
		func(ctx context.Context) (ThermalShadowHoldStatus, error) {
			return r.InspectThermalShadowHold(ctx, scope, facility)
		},
		func(ctx context.Context) (AllocationGPUCreateLineage, error) {
			return r.ReadAllocationGPUCreateLineage(ctx, s, pins)
		},
		reader.ReadJobDRAClaimRoster,
		func(ctx context.Context, src ThermalShadowClaimSource) (ThermalShadowPlacementObservation, error) {
			return r.collectThermalShadowPlacementObservation(ctx, s, facility, src.Binding, observer, leaseReader, pins, reader, src.Query, src.Kubelet, heartbeatAge, leaseAge, maxWindow, project)
		})
}

func jobRosterQuery(l AllocationGPUCreateLineage) provider.KubernetesJobQuery {
	return provider.KubernetesJobQuery{TenantID: l.Scope.TenantID, WorkloadID: l.Scope.WorkloadID, DesiredGeneration: l.Request.DesiredGeneration, Namespace: l.Scope.Namespace, JobName: l.JobName, ExpectedJobUID: l.JobUID}
}

// matchJobClaimSources requires the exact roster set before any per-Claim
// external collection. A missing, extra, ambiguous or cross-cluster route
// is not a partial positive result.
func matchJobClaimSources(s AllocationGPUReadScope, l AllocationGPUCreateLineage, roster provider.JobDRAClaimRoster, sources []ThermalShadowClaimSource) ([]ThermalShadowClaimSource, bool) {
	if len(roster.Members) == 0 || len(roster.Members) > provider.MaxJobDRAClaimMembers || len(sources) != len(roster.Members) ||
		roster.Job.Namespace != s.Namespace || roster.Job.UID != l.JobUID || roster.Job.Name != l.JobName ||
		roster.Job.ResourceVersion == "" || roster.PodListResourceVersion == "" {
		return nil, false
	}
	byPod := map[string]ThermalShadowClaimSource{}
	claimUIDs, claimNames, podNames := map[string]bool{}, map[string]bool{}, map[string]bool{}
	byHost, byNode, byName := map[string]hostidentity.Binding{}, map[string]hostidentity.Binding{}, map[string]hostidentity.Binding{}
	nodeNames := map[string]string{}
	cluster := sources[0].Binding.ClusterScope
	for _, src := range sources {
		b, q := src.Binding, src.Query
		p, c := q.Devices.Pod, q.Devices.Pod.Claim
		if !validHostSessionBinding(b) || b.ProviderID != s.ProviderID || b.ClusterScope != cluster ||
			p.ExpectedJobUID != l.JobUID || c.Namespace != s.Namespace || q.ExpectedNodeUID != b.NodeUID ||
			c.ExpectedPodUID == "" || c.ExpectedClaimUID == "" || c.ClaimName == "" || c.PodName == "" ||
			p.ExpectedNodeName == "" || p.PodClaimAlias == "" || p.ClaimTemplateName == "" ||
			claimUIDs[c.ExpectedClaimUID] || claimNames[c.ClaimName] || podNames[c.PodName] ||
			byPod[c.ExpectedPodUID].Binding.HostID != "" {
			return nil, false
		}
		if prior, ok := nodeNames[b.NodeUID]; ok && prior != p.ExpectedNodeName {
			return nil, false
		}
		nodeNames[b.NodeUID] = p.ExpectedNodeName
		for _, check := range []struct {
			index map[string]hostidentity.Binding
			key   string
		}{{byHost, b.HostID}, {byNode, b.NodeUID}, {byName, p.ExpectedNodeName}} {
			if old, ok := check.index[check.key]; ok && old != b {
				return nil, false
			}
			check.index[check.key] = b
		}
		claimUIDs[c.ExpectedClaimUID], claimNames[c.ClaimName], podNames[c.PodName] = true, true, true
		byPod[c.ExpectedPodUID] = src
	}
	out := make([]ThermalShadowClaimSource, 0, len(sources))
	for _, member := range roster.Members {
		src, ok := byPod[member.Pod.UID]
		p := src.Query.Devices.Pod
		if !ok || member.Pod.Namespace != s.Namespace || member.Pod.ResourceVersion == "" ||
			member.Pod.Name != p.Claim.PodName || member.NodeName != p.ExpectedNodeName ||
			member.ClaimName != p.Claim.ClaimName || member.ClaimAlias != p.PodClaimAlias ||
			member.ClaimTemplateName != p.ClaimTemplateName {
			return nil, false
		}
		out = append(out, src)
		delete(byPod, member.Pod.UID)
	}
	return out, len(byPod) == 0
}

func collectThermalShadowJobPlacement(ctx context.Context, s AllocationGPUReadScope, facility string, sources []ThermalShadowClaimSource, maxWindow time.Duration,
	readHold func(context.Context) (ThermalShadowHoldStatus, error),
	readLineage func(context.Context) (AllocationGPUCreateLineage, error),
	readRoster func(context.Context, provider.KubernetesJobQuery) (provider.JobDRAClaimRoster, error),
	collect func(context.Context, ThermalShadowClaimSource) (ThermalShadowPlacementObservation, error),
) (ThermalShadowJobPlacementObservation, error) {
	fail := func() (ThermalShadowJobPlacementObservation, error) {
		return ThermalShadowJobPlacementObservation{}, ErrThermalShadowPlacementUnproven
	}
	if ctx == nil || ctx.Err() != nil || facility == "" || len(sources) == 0 || len(sources) > provider.MaxJobDRAClaimMembers || maxWindow <= 0 || maxWindow > 30*time.Second {
		return fail()
	}
	ctx, cancel := context.WithTimeout(ctx, maxWindow)
	defer cancel()
	start := time.Now().UTC()
	h, err := readHold(ctx)
	if err != nil || ctx.Err() != nil || !h.Held || h.FacilityID != facility || len(h.HostCharges) == 0 {
		return fail()
	}
	l, err := readLineage(ctx)
	if err != nil || ctx.Err() != nil || l.Scope != s || h.Generation <= 0 || l.Request.OperationID != h.CreateOperationID || l.Request.DesiredGeneration != uint64(h.Generation) {
		return fail()
	}
	q := jobRosterQuery(l)
	roster, err := readRoster(ctx, q)
	if err != nil || ctx.Err() != nil {
		return fail()
	}
	ordered, ok := matchJobClaimSources(s, l, roster, sources)
	if !ok {
		return fail()
	}
	out := ThermalShadowJobPlacementObservation{Lineage: l, Roster: roster, FacilityID: h.FacilityID, TopologyRevision: h.TopologyRevision, DemandSHA256: h.DemandSHA256, DeclarationExpired: h.EvidenceExpired,
		ObservedFrom: start, ValidUntil: start.Add(maxWindow)}
	for round := 0; round < 2; round++ {
		roundStart := time.Now().UTC()
		// DRA device names are driver/pool scoped, not physical GPU IDs.
		// Duplicate exclusive scheduler addresses in this exact cluster
		// cannot be treated as two independent devices.
		devices := map[[3]string]bool{}
		slices := map[string][4]string{}
		observedHosts := map[hostidentity.ObservationScope]bool{}
		for i, src := range ordered {
			p, err := collect(ctx, src)
			now := time.Now().UTC()
			b, c := src.Binding, src.Query.Devices.Pod.Claim
			host := hostidentity.ObservationScope{TenantID: s.TenantID, HostID: b.HostID, ProviderID: b.ProviderID, ClusterScope: b.ClusterScope, NodeUID: b.NodeUID}
			if err != nil || ctx.Err() != nil || p.Lineage != l || p.Host != host || p.FacilityID != h.FacilityID || p.TopologyRevision != h.TopologyRevision ||
				p.DemandSHA256 != h.DemandSHA256 || p.DeclarationExpired != h.EvidenceExpired || p.PodUID != c.ExpectedPodUID || p.ClaimUID != c.ExpectedClaimUID ||
				p.PodResourceVersion != roster.Members[i].Pod.ResourceVersion || p.ClaimResourceVersion == "" ||
				p.ObservedAt.Before(roundStart) || p.ObservedAt.After(now) || !now.Before(p.ValidUntil) ||
				len(p.ScheduledDevices) == 0 || p.ScheduledDeviceCount != len(p.ScheduledDevices) || p.PodPluginReferenceCount < 0 {
				return fail()
			}
			var want []observation.ThermalHostCharge
			for _, charge := range h.HostCharges {
				if charge.Host == host {
					want = append(want, charge)
				} else if charge.Host.HostID == host.HostID ||
					(charge.Host.ClusterScope == host.ClusterScope && charge.Host.NodeUID == host.NodeUID) {
					return fail()
				}
			}
			if len(want) > 0 {
				if p.Result != ThermalDeclaredHostMatch || !reflect.DeepEqual(want, p.DeclaredHostCharges) {
					return fail()
				}
			} else if p.Result != ThermalUndeclaredHost || len(p.DeclaredHostCharges) != 0 {
				return fail()
			}
			for _, d := range p.ScheduledDevices {
				key := [3]string{d.Driver, d.Pool, d.Device}
				if d.Driver == "" || d.Pool == "" || d.Device == "" || d.NodeUID != host.NodeUID || d.PodUID != p.PodUID ||
					d.ClaimUID != p.ClaimUID || d.PodResourceVersion != p.PodResourceVersion || d.ClaimResourceVersion != p.ClaimResourceVersion ||
					d.SliceUID == "" || d.SliceResourceVersion == "" || devices[key] {
					return fail()
				}
				slice := [4]string{d.SliceResourceVersion, d.NodeUID, d.Driver, d.Pool}
				if prior, ok := slices[d.SliceUID]; ok && prior != slice {
					return fail()
				}
				slices[d.SliceUID], devices[key] = slice, true
			}
			if p.ValidUntil.Before(out.ValidUntil) {
				out.ValidUntil = p.ValidUntil
			}
			if round == 0 {
				out.Members = append(out.Members, p)
				out.PodPluginReferenceCount += p.PodPluginReferenceCount
			} else {
				first, current := out.Members[i], p
				first.ObservedAt, first.ValidUntil = time.Time{}, time.Time{}
				current.ObservedAt, current.ValidUntil = time.Time{}, time.Time{}
				if !reflect.DeepEqual(first, current) {
					return fail()
				}
			}
			observedHosts[host] = true
		}
		if round == 0 {
			declared := map[hostidentity.ObservationScope]bool{}
			for _, charge := range h.HostCharges {
				declared[charge.Host] = true
			}
			for host := range declared {
				if !observedHosts[host] {
					out.DeclaredHostsWithoutObservation = append(out.DeclaredHostsWithoutObservation, host)
				}
			}
			for host := range observedHosts {
				if !declared[host] {
					out.UndeclaredHosts = append(out.UndeclaredHosts, host)
				}
			}
			for _, hosts := range [][]hostidentity.ObservationScope{out.DeclaredHostsWithoutObservation, out.UndeclaredHosts} {
				sort.Slice(hosts, func(i, j int) bool { return hosts[i].HostID < hosts[j].HostID })
			}
		}
	}
	afterRoster, err := readRoster(ctx, q)
	if err != nil || ctx.Err() != nil || !reflect.DeepEqual(roster, afterRoster) {
		return fail()
	}
	afterHold, err := readHold(ctx)
	if err != nil || ctx.Err() != nil || !reflect.DeepEqual(h, afterHold) {
		return fail()
	}
	afterLineage, err := readLineage(ctx)
	now := time.Now().UTC()
	if err != nil || ctx.Err() != nil || afterLineage != l || !now.Before(out.ValidUntil) {
		return fail()
	}
	out.ObservedThrough = now
	return out, nil
}

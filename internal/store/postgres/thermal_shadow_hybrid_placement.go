package postgres

import (
	"context"
	"database/sql"
	"reflect"
	"slices"
	"sort"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/identity"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// ThermalShadowHybridPlacement correlates the supported current Job DRA
// roster with positive plugin references to the same signed dual-exposed
// device inventory. Counts are candidate identities/references, not
// physical utilization, GPU readiness, power or release authority.
type ThermalShadowHybridPlacement struct {
	Job                            ThermalShadowJobPlacementObservation
	InventoryDigest, AliasDigest   string
	PoolFence                      pd.InventoryRevisionFence
	DistinctSignedDeviceCandidates int
	UnmappedPluginReferences       int
	ConflictingPhysicalCandidates  []string
	DeclaredFreeConflictCandidates []string
	ValidUntil                     time.Time
}

type thermalHybridAuthority struct {
	Grant     pd.PoolGrantSnapshot
	Authority pd.InventoryPoolAuthority
	Routes    []poolHostBinding
}

// CollectThermalShadowHybridJobPlacement uses the existing restricted Pool
// grant/source/host-route readers. Principal and full PD binding must come
// from trusted routing, not request bodies or the signed evidence. Host API
// and kubelet readers must independently be pinned to those routes. No
// production endpoint or new grants are mounted by this experiment.
func (r *Repository) CollectThermalShadowHybridJobPlacement(ctx context.Context, s AllocationGPUReadScope, facility string,
	observer *sql.DB, leaseReader boundNodeLeaseReader, pins AllocationGPUCreatePinReader,
	reader *provider.KubernetesObservationReader, sources []ThermalShadowClaimSource,
	grants *PoolGrantReader, principal identity.WorkloadPrincipal, binding pd.InventoryPoolBinding,
	readEvidence func(context.Context, pd.InventoryRevisionFence) (pd.InventoryPoolEvidence, error),
	heartbeatAge, leaseAge, maxWindow time.Duration,
) (ThermalShadowHybridPlacement, error) {
	if r == nil || r.db == nil || grants == nil || observer == nil || leaseReader == nil || pins == nil || reader == nil ||
		heartbeatAge <= 0 || leaseAge <= 0 || readEvidence == nil {
		return ThermalShadowHybridPlacement{}, ErrThermalShadowPlacementUnproven
	}
	return collectThermalShadowHybridPlacement(ctx, s, binding, sources, maxWindow,
		func(ctx context.Context) (thermalHybridAuthority, error) {
			fail := func() (thermalHybridAuthority, error) {
				return thermalHybridAuthority{}, ErrThermalShadowPlacementUnproven
			}
			g, err := grants.Read(ctx, principal, binding)
			if err != nil {
				return fail()
			}
			routes, err := grants.readPoolHostRoutes(ctx, g)
			if err != nil {
				return fail()
			}
			a, err := grants.ReadPoolSourceAuthority(ctx, g)
			if err != nil {
				return fail()
			}
			after, err := grants.readPoolHostRoutes(ctx, g)
			if err != nil || !slices.Equal(routes, after) {
				return fail()
			}
			return thermalHybridAuthority{Grant: g, Authority: a, Routes: routes}, nil
		}, readEvidence,
		func(ctx context.Context, project thermalDeviceProjector) (ThermalShadowJobPlacementObservation, error) {
			return r.collectThermalShadowJobPlacementWithDevices(ctx, s, facility, observer, leaseReader, pins, reader, sources, heartbeatAge, leaseAge, maxWindow, project)
		})
}

func validThermalHybridAuthority(now time.Time, b pd.InventoryPoolBinding, src []ThermalShadowClaimSource, a thermalHybridAuthority) bool {
	g, p := a.Grant, a.Authority
	if !g.ValidFor(b) || now.Before(g.ObservedAt) || !now.Before(g.ExpiresAt) || !p.Registered || p.Fence != g.Fence ||
		p.Revision != g.GrantID || p.ProviderVersion != g.ProviderVersion || p.ObservedAt.Before(g.ObservedAt) || now.Before(p.ObservedAt) ||
		!p.ObservedAt.Before(g.ExpiresAt) || len(p.Hosts) != 0 || len(a.Routes) == 0 || len(a.Routes) > 256 {
		return false
	}
	routes := map[string]poolHostBinding{}
	for _, route := range a.Routes {
		h := route.Binding
		if !validHostSessionBinding(h) || h.ClusterScope != g.ClusterScope || h.ProviderID != b.ProviderID || route.NodeName == "" || routes[h.NodeUID].Binding.HostID != "" {
			return false
		}
		routes[h.NodeUID] = route
	}
	for _, s := range src {
		h := s.Binding
		route, ok := routes[h.NodeUID]
		if !ok || route.Binding != h || route.NodeName != s.Query.Devices.Pod.ExpectedNodeName || s.Query.ExpectedNodeUID != h.NodeUID {
			return false
		}
	}
	return true
}

func freezeThermalHybridAuthority(a thermalHybridAuthority) thermalHybridAuthority {
	a.Routes = slices.Clone(a.Routes)
	sort.Slice(a.Routes, func(i, j int) bool { return a.Routes[i].Binding.NodeUID < a.Routes[j].Binding.NodeUID })
	p := &a.Authority.Policies
	for _, v := range []*pd.SourcePolicy{&p.Inventory, &p.Aliases, &p.Health, &p.Occupancy} {
		v.PublicKey = slices.Clone(v.PublicKey)
	}
	return a
}

func collectThermalShadowHybridPlacement(ctx context.Context, s AllocationGPUReadScope, b pd.InventoryPoolBinding, sources []ThermalShadowClaimSource, maxWindow time.Duration,
	readAuthority func(context.Context) (thermalHybridAuthority, error),
	readEvidence func(context.Context, pd.InventoryRevisionFence) (pd.InventoryPoolEvidence, error),
	collect func(context.Context, thermalDeviceProjector) (ThermalShadowJobPlacementObservation, error),
) (ThermalShadowHybridPlacement, error) {
	fail := func() (ThermalShadowHybridPlacement, error) {
		return ThermalShadowHybridPlacement{}, ErrThermalShadowPlacementUnproven
	}
	if ctx == nil || ctx.Err() != nil || !b.Valid() || b.Scope.Tenant != s.TenantID || b.Scope.Project != s.ProjectID || b.Scope.Pool != s.PoolID || b.ProviderID != s.ProviderID ||
		len(sources) == 0 || len(sources) > provider.MaxJobDRAClaimMembers || maxWindow <= 0 || maxWindow > 30*time.Second || readAuthority == nil || readEvidence == nil || collect == nil {
		return fail()
	}
	ctx, cancel := context.WithTimeout(ctx, maxWindow)
	defer cancel()
	start := time.Now().UTC()
	before, err := readAuthority(ctx)
	if err != nil || ctx.Err() != nil || !validThermalHybridAuthority(time.Now().UTC(), b, sources, before) {
		return fail()
	}
	before = freezeThermalHybridAuthority(before)
	authority := before.Authority
	e, err := readEvidence(ctx, authority.Fence)
	if err != nil || ctx.Err() != nil {
		return fail()
	}
	inventory, err := pd.VerifyInventory(authority.ObservedAt, e.Inventory, e.InventorySignature, authority.Policies.Inventory)
	if err != nil {
		return fail()
	}
	aliases, err := pd.VerifyDeviceAliases(authority.ObservedAt, inventory, e.Aliases, e.AliasSignature, authority.Policies.Aliases)
	if err != nil {
		return fail()
	}
	now := time.Now().UTC()
	if _, err := pd.ProjectInventoryHostCoverage(now, inventory, authority.Fence, nil); err != nil || !now.Before(aliases.ValidUntil()) {
		return fail()
	}
	job, err := collect(ctx, func(input AllocationScheduledPluginInputs) (pd.ClaimDeviceOverlap, error) {
		if input.Lineage.Scope != s {
			return pd.ClaimDeviceOverlap{}, ErrThermalShadowPlacementUnproven
		}
		in := input.Inputs
		return pd.ProjectClaimDeviceOverlap(time.Now().UTC(), inventory, aliases, authority.Fence, in.Observed.NodeUID, s.Namespace, in.Observed, in.Scheduled, in.ScheduledObservedAt, maxWindow)
	})
	if err != nil || ctx.Err() != nil || job.Lineage.Scope != s || len(job.Members) != len(sources) || job.ObservedFrom.Before(start) {
		return fail()
	}
	after, err := readAuthority(ctx)
	now = time.Now().UTC()
	if err != nil || ctx.Err() != nil || !validThermalHybridAuthority(now, b, sources, after) || !before.Grant.SameGrant(after.Grant) ||
		after.Authority.ObservedAt.Before(before.Authority.ObservedAt) {
		return fail()
	}
	after = freezeThermalHybridAuthority(after)
	// Observation timestamps advance; grant, route, revisions and every
	// current signer policy must remain exactly the same.
	before.Authority.ObservedAt, after.Authority.ObservedAt = time.Time{}, time.Time{}
	if !reflect.DeepEqual(before.Authority, after.Authority) || !slices.Equal(before.Routes, after.Routes) {
		return fail()
	}
	expiry := minTime(start.Add(maxWindow), job.ValidUntil, before.Grant.ExpiresAt, inventory.ValidUntil(), aliases.ValidUntil())
	if !now.Before(expiry) {
		return fail()
	}
	out, err := summarizeThermalHybridPlacement(job, authority.Fence, inventory.ContentDigest(), aliases.ContentDigest())
	if err != nil {
		return fail()
	}
	out.ValidUntil = expiry
	out.Job.ValidUntil = expiry
	for i := range out.Job.Members {
		out.Job.Members[i].ValidUntil = minTime(out.Job.Members[i].ValidUntil, expiry)
	}
	return out, nil
}

func minTime(first time.Time, rest ...time.Time) time.Time {
	for _, v := range rest {
		if v.Before(first) {
			first = v
		}
	}
	return first
}

func summarizeThermalHybridPlacement(job ThermalShadowJobPlacementObservation, fence pd.InventoryRevisionFence, inventoryDigest, aliasDigest string) (ThermalShadowHybridPlacement, error) {
	fail := func() (ThermalShadowHybridPlacement, error) {
		return ThermalShadowHybridPlacement{}, ErrThermalShadowPlacementUnproven
	}
	if len(job.Members) == 0 || len(job.Members) > provider.MaxJobDRAClaimMembers || inventoryDigest == "" || aliasDigest == "" {
		return fail()
	}
	out := ThermalShadowHybridPlacement{Job: job, PoolFence: fence, InventoryDigest: inventoryDigest, AliasDigest: aliasDigest}
	claims := map[string]string{}
	conflicts, declaredFree := map[string]bool{}, map[string]bool{}
	pods, claimIDs := map[string]bool{}, map[string]bool{}
	pluginTotal := 0
	for _, p := range job.Members {
		if p.PodUID == "" || p.ClaimUID == "" || pods[p.PodUID] || claimIDs[p.ClaimUID] {
			return fail()
		}
		pods[p.PodUID], claimIDs[p.ClaimUID] = true, true
		o := p.DeviceOverlap
		if o == nil || o.InventoryDigest != inventoryDigest || o.AliasDigest != aliasDigest || o.NodeUID != p.Host.NodeUID || o.PodUID != p.PodUID || o.ClaimUID != p.ClaimUID || o.UnmappedPluginReferences < 0 {
			return fail()
		}
		seen := map[string]bool{}
		scheduled, plugin := 0, o.UnmappedPluginReferences
		for _, d := range o.Devices {
			if d.PhysicalUID == "" || seen[d.PhysicalUID] || d.PluginReferences < 0 {
				return fail()
			}
			seen[d.PhysicalUID] = true
			switch d.Result {
			case "MATCHED_CANDIDATE":
				if !d.Scheduled || d.PluginReferences == 0 {
					return fail()
				}
			case "NOT_OBSERVED":
				if !d.Scheduled || d.PluginReferences != 0 {
					return fail()
				}
			case "PLUGIN_OUTSIDE_DRA_SET":
				if d.Scheduled || d.PluginReferences == 0 {
					return fail()
				}
			case "OWNER_CONFLICT", "REVISION_MISMATCH":
				if !d.Scheduled && d.PluginReferences == 0 {
					return fail()
				}
			default:
				return fail()
			}
			if d.Scheduled {
				scheduled++
			}
			plugin += d.PluginReferences
			if old, ok := claims[d.PhysicalUID]; ok && old != p.PodUID {
				conflicts[d.PhysicalUID] = true
			}
			claims[d.PhysicalUID] = p.PodUID
			if d.ConflictsWithDeclaredFree {
				if d.DeclaredState != "FREE" {
					return fail()
				}
				declaredFree[d.PhysicalUID] = true
			}
			if d.Result == "OWNER_CONFLICT" || d.Result == "REVISION_MISMATCH" {
				conflicts[d.PhysicalUID] = true
			}
		}
		if scheduled != p.ScheduledDeviceCount || plugin != p.PodPluginReferenceCount {
			return fail()
		}
		out.UnmappedPluginReferences += o.UnmappedPluginReferences
		pluginTotal += plugin
	}
	if pluginTotal != job.PodPluginReferenceCount {
		return fail()
	}
	out.DistinctSignedDeviceCandidates = len(claims)
	for id := range conflicts {
		out.ConflictingPhysicalCandidates = append(out.ConflictingPhysicalCandidates, id)
	}
	sort.Strings(out.ConflictingPhysicalCandidates)
	for id := range declaredFree {
		out.DeclaredFreeConflictCandidates = append(out.DeclaredFreeConflictCandidates, id)
	}
	sort.Strings(out.DeclaredFreeConflictCandidates)
	return out, nil
}

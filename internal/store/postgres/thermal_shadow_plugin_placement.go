package postgres

import (
	"context"
	"database/sql"
	"reflect"
	"slices"
	"sort"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/identity"
	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// ThermalShadowPluginSource binds one authorized Host route to its independently
// pinned Node-local kubelet. Neither a tenant nor a signed device declaration
// can select this route. One source per current supported roster Node.
type ThermalShadowPluginSource struct {
	Binding  hostidentity.Binding
	NodeName string
	Kubelet  gpuobservation.PodResourcesReader
}

type ThermalShadowPluginHost struct {
	Host     hostidentity.ObservationScope
	NodeName string
	PodUIDs  []string
	Result   ThermalShadowPlacementResult
	// Historical charges occur once per Host, not once per current Pod.
	DeclaredHostCharges []observation.ThermalHostCharge
}

// ThermalShadowPluginPlacement compares current positive reference candidates
// with immutable historical placement declarations. It is an unmounted
// read-only diagnostic, never a capacity, actual thermal load, readiness,
// release, refund, or whole historical/future allocation assertion.
type ThermalShadowPluginPlacement struct {
	Lineage                                                                  AllocationGPUCreateLineage
	Placement                                                                provider.JobPluginPlacement
	FacilityID, TopologyRevision, BudgetRevision, BudgetSHA256, DemandSHA256 string
	DeclarationExpired                                                       bool
	Hosts                                                                    []ThermalShadowPluginHost
	DeclaredHostsWithoutObservation, UndeclaredHosts                         []hostidentity.ObservationScope
	ObservedFrom, ObservedThrough, ValidUntil                                time.Time
}

type thermalPluginAuthority struct {
	Grant  pd.PoolGrantSnapshot
	Routes []poolHostBinding
	Policy pd.SourcePolicy
}

// CollectThermalShadowPluginJobPlacement reuses the restricted Pool grant and
// host-route/observer readers and durable current CREATE pin. The separate
// readPolicy callback must resolve current plugin-only authority from trusted
// deployment configuration (not the evidence, not the DRA inventory role).
// Its before/after comparison is not a production source registry. The
// operator independently binds all API, Lease and kubelet readers to the
// authorized physical cluster. No write transaction spans external reads.
func (r *Repository) CollectThermalShadowPluginJobPlacement(ctx context.Context, s AllocationGPUReadScope, facility, resourceName string,
	observer *sql.DB, leaseReader boundNodeLeaseReader, pins AllocationGPUCreatePinReader,
	reader *provider.KubernetesObservationReader, sources []ThermalShadowPluginSource,
	grants *PoolGrantReader, principal identity.WorkloadPrincipal, binding pd.InventoryPoolBinding,
	readPolicy func(context.Context, pd.InventoryRevisionFence) (pd.SourcePolicy, error),
	readEvidence func(context.Context, pd.InventoryRevisionFence) (pd.PluginOnlyInventoryClaim, []byte, error),
	heartbeatAge, leaseAge, maxWindow time.Duration) (ThermalShadowPluginPlacement, error) {
	if r == nil || r.db == nil || observer == nil || leaseReader == nil || pins == nil || reader == nil ||
		grants == nil || readPolicy == nil || readEvidence == nil || heartbeatAge <= 0 || leaseAge <= 0 {
		return ThermalShadowPluginPlacement{}, ErrThermalShadowPlacementUnproven
	}
	scope := observation.ThermalAllocationScope{TenantID: s.TenantID, ProjectID: s.ProjectID, WorkloadID: s.WorkloadID, AllocationID: s.AllocationID, ProviderID: s.ProviderID, PoolID: s.PoolID}
	return collectThermalShadowPluginPlacement(ctx, s, facility, resourceName, binding, sources, maxWindow,
		func(ctx context.Context) (thermalPluginAuthority, error) {
			fail := func() (thermalPluginAuthority, error) {
				return thermalPluginAuthority{}, ErrThermalShadowPlacementUnproven
			}
			g, err := grants.Read(ctx, principal, binding)
			if err != nil {
				return fail()
			}
			routes, err := grants.readPoolHostRoutes(ctx, g)
			if err != nil {
				return fail()
			}
			p, err := readPolicy(ctx, g.Fence)
			if err != nil {
				return fail()
			}
			// The independent policy read cannot hide route/grant revocation.
			current, err := grants.Read(ctx, principal, binding)
			if err != nil || !g.SameGrant(current) {
				return fail()
			}
			after, err := grants.readPoolHostRoutes(ctx, current)
			if err != nil || !slices.Equal(routes, after) {
				return fail()
			}
			return thermalPluginAuthority{Grant: current, Routes: after, Policy: p}, nil
		}, readEvidence,
		func(ctx context.Context) (ThermalShadowHoldStatus, error) {
			return r.InspectThermalShadowHold(ctx, scope, facility)
		},
		func(ctx context.Context) (AllocationGPUCreateLineage, error) {
			return r.ReadAllocationGPUCreateLineage(ctx, s, pins)
		},
		func(ctx context.Context, src ThermalShadowPluginSource) (hostidentity.HostLiveness, error) {
			return observeRestrictedHostLiveness(ctx, observer, s.TenantID, src.Binding, s.ProjectID, src.NodeName, leaseReader, heartbeatAge, leaseAge, maxWindow)
		},
		func(ctx context.Context, q provider.KubernetesJobQuery, inv pd.VerifiedPluginOnlyInventory, fence pd.InventoryRevisionFence, src []provider.JobPluginNodeSource) (provider.JobPluginPlacement, error) {
			return reader.CollectJobPluginPlacement(ctx, q, resourceName, inv, fence, src, maxWindow)
		})
}

func pluginSourceHost(s AllocationGPUReadScope, src ThermalShadowPluginSource) hostidentity.ObservationScope {
	b := src.Binding
	return hostidentity.ObservationScope{TenantID: s.TenantID, HostID: b.HostID, ProviderID: b.ProviderID, ClusterScope: b.ClusterScope, NodeUID: b.NodeUID}
}

func validThermalPluginAuthority(now time.Time, b pd.InventoryPoolBinding, sources []ThermalShadowPluginSource, a thermalPluginAuthority) bool {
	g, p := a.Grant, a.Policy
	if !g.ValidFor(b) || now.Before(g.ObservedAt) || !now.Before(g.ExpiresAt) ||
		p.Scope != b.Scope || p.ProviderID != b.ProviderID || p.ClusterUID != b.ClusterUID ||
		now.Before(p.ValidFrom) || !now.Before(p.ValidUntil) || len(a.Routes) == 0 || len(a.Routes) > 256 {
		return false
	}
	routes := map[string]poolHostBinding{}
	hosts, names := map[string]bool{}, map[string]bool{}
	for _, route := range a.Routes {
		h := route.Binding
		if !validHostSessionBinding(h) || h.ClusterScope != g.ClusterScope || h.ProviderID != b.ProviderID ||
			route.NodeName == "" || routes[h.NodeUID].Binding.HostID != "" || hosts[h.HostID] || names[route.NodeName] {
			return false
		}
		routes[h.NodeUID] = route
		hosts[h.HostID], names[route.NodeName] = true, true
	}
	seen := map[string]bool{}
	for _, src := range sources {
		h := src.Binding
		route, ok := routes[h.NodeUID]
		if !ok || route.Binding != h || route.NodeName != src.NodeName || seen[h.NodeUID] ||
			src.Kubelet == nil {
			return false
		}
		seen[h.NodeUID] = true
	}
	return true
}

func freezeThermalPluginAuthority(a thermalPluginAuthority) thermalPluginAuthority {
	a.Routes = slices.Clone(a.Routes)
	a.Policy.PublicKey = slices.Clone(a.Policy.PublicKey)
	sort.Slice(a.Routes, func(i, j int) bool { return a.Routes[i].Binding.NodeUID < a.Routes[j].Binding.NodeUID })
	return a
}

func collectThermalShadowPluginPlacement(ctx context.Context, s AllocationGPUReadScope, facility, resourceName string, b pd.InventoryPoolBinding, sources []ThermalShadowPluginSource, maxWindow time.Duration,
	readAuthority func(context.Context) (thermalPluginAuthority, error),
	readEvidence func(context.Context, pd.InventoryRevisionFence) (pd.PluginOnlyInventoryClaim, []byte, error),
	readHold func(context.Context) (ThermalShadowHoldStatus, error),
	readLineage func(context.Context) (AllocationGPUCreateLineage, error),
	liveness func(context.Context, ThermalShadowPluginSource) (hostidentity.HostLiveness, error),
	collect func(context.Context, provider.KubernetesJobQuery, pd.VerifiedPluginOnlyInventory, pd.InventoryRevisionFence, []provider.JobPluginNodeSource) (provider.JobPluginPlacement, error),
) (ThermalShadowPluginPlacement, error) {
	fail := func() (ThermalShadowPluginPlacement, error) {
		return ThermalShadowPluginPlacement{}, ErrThermalShadowPlacementUnproven
	}
	if ctx == nil || ctx.Err() != nil || !b.Valid() || b.Scope.Tenant != s.TenantID || b.Scope.Project != s.ProjectID ||
		b.Scope.Pool != s.PoolID || b.ProviderID != s.ProviderID || facility == "" || resourceName == "" ||
		len(sources) == 0 || len(sources) > provider.MaxJobPluginMembers || maxWindow <= 0 || maxWindow > 30*time.Second ||
		readAuthority == nil || readEvidence == nil || readHold == nil || readLineage == nil || liveness == nil || collect == nil {
		return fail()
	}
	ctx, cancel := context.WithTimeout(ctx, maxWindow)
	defer cancel()
	start := time.Now().UTC()
	before, err := readAuthority(ctx)
	if err != nil || ctx.Err() != nil || !validThermalPluginAuthority(time.Now().UTC(), b, sources, before) {
		return fail()
	}
	before = freezeThermalPluginAuthority(before)
	claim, sig, err := readEvidence(ctx, before.Grant.Fence)
	if err != nil || ctx.Err() != nil {
		return fail()
	}
	now := time.Now().UTC()
	inv, err := pd.VerifyPluginOnlyInventory(now, claim, sig, before.Policy)
	if err != nil || !inv.ValidFor(now, before.Grant.Fence) {
		return fail()
	}
	for _, d := range inv.Devices() {
		if d.ResourceName != resourceName {
			return fail()
		}
	}
	h, err := readHold(ctx)
	if err != nil || ctx.Err() != nil || !h.Held || h.FacilityID != facility || len(h.HostCharges) == 0 || h.Generation <= 0 || h.CreateOperationID == "" {
		return fail()
	}
	h.HostCharges = slices.Clone(h.HostCharges)
	l, err := readLineage(ctx)
	if err != nil || ctx.Err() != nil || l.Scope != s || l.JobName == "" || l.JobUID == "" || l.WorkloadVersion <= 0 || l.AllocationVersion <= 0 || l.CreateVersion == 0 ||
		l.Request.OperationID != h.CreateOperationID || l.Request.DesiredGeneration != uint64(h.Generation) {
		return fail()
	}
	expiry := minTime(start.Add(maxWindow), before.Grant.ExpiresAt, inv.ValidUntil())
	first := map[hostidentity.ObservationScope]hostidentity.HostLivenessReceipt{}
	nodeSources := make([]provider.JobPluginNodeSource, 0, len(sources))
	for _, src := range sources {
		host := pluginSourceHost(s, src)
		if !host.Valid() || !gpuobservation.ValidIdentityScope(src.NodeName, host.NodeUID, s.Namespace) {
			return fail()
		}
		live, err := liveness(ctx, src)
		receipt, ok := live.Receipt()
		now := time.Now().UTC()
		at, until, valid := receipt.Window(host, now)
		if err != nil || ctx.Err() != nil || !ok || !valid || at.Before(start) {
			return fail()
		}
		expiry = minTime(expiry, until)
		first[host] = receipt
		nodeSources = append(nodeSources, provider.JobPluginNodeSource{NodeName: src.NodeName, NodeUID: host.NodeUID, Kubelet: src.Kubelet})
	}
	collectStart := time.Now().UTC()
	if !collectStart.Before(expiry) {
		return fail()
	}
	job, err := collect(ctx, jobRosterQuery(l), inv, before.Grant.Fence, nodeSources)
	now = time.Now().UTC()
	if err != nil || ctx.Err() != nil || job.InventoryDigest != inv.ContentDigest() || job.PoolFence != before.Grant.Fence || job.Roster.ResourceName != resourceName ||
		job.ObservedFrom.Before(collectStart) || job.ObservedThrough.Before(job.ObservedFrom) || job.ObservedThrough.After(now) ||
		!now.Before(job.ValidUntil) {
		return fail()
	}
	expiry = minTime(expiry, job.ValidUntil)
	out, err := compareThermalShadowPluginPlacement(s, h, l, job, sources)
	if err != nil {
		return fail()
	}
	second := map[hostidentity.ObservationScope]hostidentity.HostLivenessReceipt{}
	for _, src := range sources {
		host := pluginSourceHost(s, src)
		live, err := liveness(ctx, src)
		receipt, ok := live.Receipt()
		now := time.Now().UTC()
		at, _, valid := receipt.Window(host, now)
		if err != nil || ctx.Err() != nil || !ok || !valid || at.Before(job.ObservedThrough) {
			return fail()
		}
		second[host] = receipt
	}
	afterHold, err := readHold(ctx)
	if err != nil || ctx.Err() != nil || !reflect.DeepEqual(h, afterHold) {
		return fail()
	}
	afterLineage, err := readLineage(ctx)
	if err != nil || ctx.Err() != nil || afterLineage != l {
		return fail()
	}
	after, err := readAuthority(ctx)
	now = time.Now().UTC()
	if err != nil || ctx.Err() != nil || !validThermalPluginAuthority(now, b, sources, after) || !before.Grant.SameGrant(after.Grant) {
		return fail()
	}
	after = freezeThermalPluginAuthority(after)
	if !slices.Equal(before.Routes, after.Routes) || !reflect.DeepEqual(before.Policy, after.Policy) {
		return fail()
	}
	for host, receipt := range first {
		current, ok := hostidentity.RecheckHostLivenessReceipt(host, receipt, second[host], now)
		_, until, valid := current.Window(host, now)
		if !ok || !valid {
			return fail()
		}
		expiry = minTime(expiry, until)
	}
	if !now.Before(expiry) || !inv.ValidFor(now, after.Grant.Fence) {
		return fail()
	}
	out.ObservedFrom, out.ObservedThrough, out.ValidUntil = start, now, expiry
	out.Placement.ValidUntil = expiry
	for i := range out.Placement.Members {
		out.Placement.Members[i].ValidUntil = minTime(out.Placement.Members[i].ValidUntil, expiry)
	}
	return out, nil
}

// compareThermalShadowPluginPlacement consumes only the internal bracketed
// collector result. History comes from InspectThermalShadowHold, not the
// current signed device inventory or caller-provided host/rack claims.
func compareThermalShadowPluginPlacement(s AllocationGPUReadScope, h ThermalShadowHoldStatus, l AllocationGPUCreateLineage, job provider.JobPluginPlacement, sources []ThermalShadowPluginSource) (ThermalShadowPluginPlacement, error) {
	fail := func() (ThermalShadowPluginPlacement, error) {
		return ThermalShadowPluginPlacement{}, ErrThermalShadowPlacementUnproven
	}
	r := job.Roster
	if r.Job.Namespace != s.Namespace || r.Job.Name != l.JobName || r.Job.UID != l.JobUID || r.Job.ResourceVersion == "" || r.PodListResourceVersion == "" ||
		len(r.Members) == 0 || len(r.Members) > provider.MaxJobPluginMembers || len(r.Members) != len(job.Members) {
		return fail()
	}
	out := ThermalShadowPluginPlacement{Lineage: l, Placement: job, FacilityID: h.FacilityID, TopologyRevision: h.TopologyRevision, BudgetRevision: h.BudgetRevision, BudgetSHA256: h.BudgetSHA256, DemandSHA256: h.DemandSHA256, DeclarationExpired: h.EvidenceExpired}
	byName := map[string]*ThermalShadowPluginHost{}
	observed := map[hostidentity.ObservationScope]bool{}
	for _, src := range sources {
		host := pluginSourceHost(s, src)
		if !host.Valid() || byName[src.NodeName] != nil || observed[host] {
			return fail()
		}
		byName[src.NodeName] = &ThermalShadowPluginHost{Host: host, NodeName: src.NodeName, Result: ThermalUndeclaredHost}
		observed[host] = true
	}
	pods, names := map[string]bool{}, map[string]bool{}
	for i, m := range r.Members {
		p := job.Members[i]
		host, ok := byName[m.NodeName]
		if !ok || m.Pod.Namespace != s.Namespace || m.Pod.Name == "" || m.Pod.UID == "" || m.Pod.ResourceVersion == "" ||
			pods[m.Pod.UID] || names[m.Pod.Name] || p.NodeUID != host.Host.NodeUID || p.Namespace != s.Namespace ||
			p.PodUID != m.Pod.UID || p.PodResourceVersion != m.Pod.ResourceVersion || p.InventoryDigest != job.InventoryDigest ||
			p.ValidUntil != job.ValidUntil {
			return fail()
		}
		pods[m.Pod.UID], names[m.Pod.Name] = true, true
		host.PodUIDs = append(host.PodUIDs, m.Pod.UID)
	}
	declared := map[hostidentity.ObservationScope]bool{}
	for _, charge := range h.HostCharges {
		if !charge.Host.Valid() || charge.Host.TenantID != s.TenantID || charge.Host.ProviderID != s.ProviderID {
			return fail()
		}
		declared[charge.Host] = true
		for _, host := range byName {
			if charge.Host == host.Host {
				host.Result = ThermalDeclaredHostMatch
				host.DeclaredHostCharges = append(host.DeclaredHostCharges, charge)
			} else if charge.Host.HostID == host.Host.HostID || (charge.Host.ClusterScope == host.Host.ClusterScope && charge.Host.NodeUID == host.Host.NodeUID) {
				return fail() // identity conflict is not an undeclared location
			}
		}
	}
	for _, host := range byName {
		if len(host.PodUIDs) == 0 {
			return fail()
		}
		sort.Strings(host.PodUIDs)
		out.Hosts = append(out.Hosts, *host)
		if !declared[host.Host] {
			out.UndeclaredHosts = append(out.UndeclaredHosts, host.Host)
		}
	}
	for host := range declared {
		if !observed[host] {
			out.DeclaredHostsWithoutObservation = append(out.DeclaredHostsWithoutObservation, host)
		}
	}
	sort.Slice(out.Hosts, func(i, j int) bool { return out.Hosts[i].Host.HostID < out.Hosts[j].Host.HostID })
	for _, hosts := range [][]hostidentity.ObservationScope{out.UndeclaredHosts, out.DeclaredHostsWithoutObservation} {
		sort.Slice(hosts, func(i, j int) bool { return hosts[i].HostID < hosts[j].HostID })
	}
	return out, nil
}

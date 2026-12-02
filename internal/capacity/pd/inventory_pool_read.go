package pd

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"time"
)

// InventoryPoolBinding identifies an independently authorized query target.
// It must be selected by trusted routing, never by a signed inventory claim.
type InventoryPoolBinding struct {
	Scope                  Scope
	ProviderID, ClusterUID string
}

// Valid checks the complete fixed PD scope and physical cluster binding.
// It does not establish that the caller is authorized for this binding.
func (b InventoryPoolBinding) Valid() bool {
	return validScope(b.Scope) && validID(b.ProviderID) && validID(b.ClusterUID)
}

// InventoryPoolAuthority is a current, independently resolved authority
// snapshot. Revision must cover the pool grant, source authorization and
// revocation state; it is not an evidence digest. ObservedAt uses the trusted
// authority clock. Registered must reflect the durable Provider lifecycle.
// A production resolver must validate the tenant/project grant, cluster UID
// mapping, signer policies and host-liveness sources before returning it.
type InventoryPoolAuthority struct {
	Fence           InventoryRevisionFence
	Policies        InventoryPoolPolicies
	Hosts           []HostCoverage
	Revision        string
	ProviderVersion int64
	Registered      bool
	ObservedAt      time.Time
}

// ReadInventoryPoolView brackets verification with two trusted authority
// reads. It never publishes a view if authority, revisions, signer policy,
// host coverage or validity changes during the read. This is an advisory
// snapshot, not an atomic transaction or a permit for GPU allocation/release.
func ReadInventoryPoolView(ctx context.Context, binding InventoryPoolBinding,
	resolve func(context.Context, InventoryPoolBinding) (InventoryPoolAuthority, error),
	readEvidence func(context.Context, InventoryRevisionFence) (InventoryPoolEvidence, error),
	maxWindow time.Duration,
) (InventoryPoolView, error) {
	fail := func() (InventoryPoolView, error) { return InventoryPoolView{}, ErrUnproven }
	if ctx == nil || resolve == nil || readEvidence == nil || !binding.Valid() ||
		maxWindow <= 0 || maxWindow > 30*time.Second {
		return fail()
	}
	ctx, cancel := context.WithTimeout(ctx, maxWindow)
	defer cancel()
	if ctx.Err() != nil {
		return fail()
	}
	valid := func(a InventoryPoolAuthority) bool {
		return a.Registered && a.ProviderVersion > 0 && validID(a.Revision) &&
			!a.ObservedAt.IsZero() && a.Fence.Scope == binding.Scope &&
			a.Fence.ProviderID == binding.ProviderID && a.Fence.ClusterUID == binding.ClusterUID &&
			a.Fence.PoolRevision > 0 && a.Fence.TopologyRevision > 0 && len(a.Hosts) <= 65536
	}
	before, err := resolve(ctx, binding)
	if err != nil || ctx.Err() != nil || !valid(before) {
		return fail()
	}
	// Freeze the first snapshot so a resolver reusing backing arrays cannot
	// hide changes to public keys or host observations on the second read.
	before = cloneInventoryPoolAuthority(before)
	evidence, err := readEvidence(ctx, before.Fence)
	if err != nil || ctx.Err() != nil {
		return fail()
	}
	view, err := VerifyInventoryPoolView(before.ObservedAt, evidence, before.Policies, before.Fence, before.Hosts)
	if err != nil || ctx.Err() != nil {
		return fail()
	}
	after, err := resolve(ctx, binding)
	if err != nil || ctx.Err() != nil || !valid(after) {
		return fail()
	}
	after = cloneInventoryPoolAuthority(after)
	if !sameInventoryPoolAuthority(before, after) ||
		after.ObservedAt.Before(before.ObservedAt) ||
		!after.ObservedAt.Before(before.ObservedAt.Add(maxWindow)) ||
		!after.ObservedAt.Before(view.Coverage.ExpiresAt) || ctx.Err() != nil {
		return fail()
	}
	return view, nil
}

func cloneInventoryPoolAuthority(a InventoryPoolAuthority) InventoryPoolAuthority {
	for _, p := range []*SourcePolicy{&a.Policies.Inventory, &a.Policies.Aliases, &a.Policies.Health, &a.Policies.Occupancy} {
		p.PublicKey = slices.Clone(p.PublicKey)
	}
	a.Hosts = slices.Clone(a.Hosts)
	slices.SortFunc(a.Hosts, func(a, b HostCoverage) int { return strings.Compare(a.NodeUID, b.NodeUID) })
	return a
}

func sameInventoryPoolAuthority(a, b InventoryPoolAuthority) bool {
	samePolicy := func(x, y SourcePolicy) bool {
		return x.Scope == y.Scope && x.ProviderID == y.ProviderID && x.ClusterUID == y.ClusterUID &&
			x.KeyID == y.KeyID && x.AdapterID == y.AdapterID && bytes.Equal(x.PublicKey, y.PublicKey) &&
			x.ValidFrom.Equal(y.ValidFrom) && x.ValidUntil.Equal(y.ValidUntil) && x.MaxAge == y.MaxAge
	}
	sameHost := func(x, y HostCoverage) bool {
		return x.Tenant == y.Tenant && x.Project == y.Project && x.ProviderID == y.ProviderID &&
			x.ClusterUID == y.ClusterUID && x.NodeUID == y.NodeUID &&
			x.ObservedAt.Equal(y.ObservedAt) && x.ExpiresAt.Equal(y.ExpiresAt)
	}
	return a.Fence == b.Fence && a.Revision == b.Revision &&
		a.ProviderVersion == b.ProviderVersion && a.Registered == b.Registered &&
		samePolicy(a.Policies.Inventory, b.Policies.Inventory) &&
		samePolicy(a.Policies.Aliases, b.Policies.Aliases) &&
		samePolicy(a.Policies.Health, b.Policies.Health) &&
		samePolicy(a.Policies.Occupancy, b.Policies.Occupancy) &&
		slices.EqualFunc(a.Hosts, b.Hosts, sameHost)
}

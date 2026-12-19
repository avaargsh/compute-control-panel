package pd

import (
	"context"
	"slices"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// ReadPoolHostInventory projects only independently authorized Pool host
// routes. Callers must supply authenticated, deployment-pinned readers, not
// request-provided grants or routes. Each resolution rereads the restricted
// authority and Host Observer. This advisory read is not an atomic revocation
// fence, a cluster-wide inventory, or a physical GPU capacity assertion.
func ReadPoolHostInventory(ctx context.Context, binding InventoryPoolBinding,
	readGrant func(context.Context, InventoryPoolBinding) (PoolGrantSnapshot, error),
	resolve func(context.Context, PoolGrantSnapshot) (InventoryPoolHostAuthority, error),
	maxWindow time.Duration,
) ([]hostidentity.HostInventoryEvidence, error) {
	if ctx == nil || readGrant == nil || resolve == nil || !binding.Valid() ||
		maxWindow <= 0 || maxWindow > 30*time.Second {
		return nil, ErrUnproven
	}
	ctx, cancel := context.WithTimeout(ctx, maxWindow)
	defer cancel()
	if ctx.Err() != nil {
		return nil, ErrUnproven
	}
	grant, err := readGrant(ctx, binding)
	if err != nil || ctx.Err() != nil || !grant.ValidFor(binding) {
		return nil, ErrUnproven
	}
	deadline := grant.ExpiresAt
	if bound := grant.ObservedAt.Add(maxWindow); bound.Before(deadline) {
		deadline = bound
	}
	read := func() (InventoryPoolAuthority, map[string]PoolHostObservation, bool) {
		snapshot, err := resolve(ctx, grant)
		a := snapshot.Authority
		if err != nil || ctx.Err() != nil || !a.Registered || a.Fence != grant.Fence ||
			a.ProviderVersion != grant.ProviderVersion || !validID(a.Revision) ||
			a.ObservedAt.Before(grant.ObservedAt) || !a.ObservedAt.Before(deadline) ||
			len(a.Hosts) != 0 || len(snapshot.Hosts) > 256 {
			return InventoryPoolAuthority{}, nil, false
		}
		// Copy receipts/routes by value and freeze signer policy key slices
		// before the next call can reuse the resolver's backing storage.
		hosts := make(map[string]PoolHostObservation, len(snapshot.Hosts))
		ids := make(map[string]bool, len(snapshot.Hosts))
		for _, observation := range snapshot.Hosts {
			r := observation.Route
			if r.Pool != binding || !r.Host.Valid() || r.Host.TenantID != binding.Scope.Tenant ||
				r.Host.ProviderID != binding.ProviderID || r.Host.ClusterScope != grant.ClusterScope ||
				ids[r.Host.HostID] {
				return InventoryPoolAuthority{}, nil, false
			}
			if _, duplicate := hosts[r.Host.NodeUID]; duplicate {
				return InventoryPoolAuthority{}, nil, false
			}
			observed, _, ok := observation.Receipt.Window(r.Host, a.ObservedAt)
			if !ok || observed.Before(grant.ObservedAt) {
				return InventoryPoolAuthority{}, nil, false
			}
			ids[r.Host.HostID] = true
			hosts[r.Host.NodeUID] = observation
		}
		return cloneInventoryPoolAuthority(a), hosts, true
	}
	before, initial, ok := read()
	if !ok || ctx.Err() != nil {
		return nil, ErrUnproven
	}
	after, current, ok := read()
	if !ok || ctx.Err() != nil || after.ObservedAt.Before(before.ObservedAt) ||
		!sameInventoryPoolAuthority(before, after) || len(initial) != len(current) {
		return nil, ErrUnproven
	}
	// The final grant read is the publication clock. No cached evidence is
	// returned if the grant has changed, expired, or its clock rolled back.
	final, err := readGrant(ctx, binding)
	if err != nil || ctx.Err() != nil || !final.ValidFor(binding) || !grant.SameGrant(final) ||
		final.ObservedAt.Before(after.ObservedAt) || !final.ObservedAt.Before(deadline) {
		return nil, ErrUnproven
	}
	result := make([]hostidentity.HostInventoryEvidence, 0, len(initial))
	for uid, old := range initial {
		next, found := current[uid]
		if !found || next.Route != old.Route {
			return nil, ErrUnproven
		}
		receipt, ok := hostidentity.RecheckHostLivenessReceipt(old.Route.Host, old.Receipt, next.Receipt, final.ObservedAt)
		if !ok {
			return nil, ErrUnproven
		}
		view, ok := receipt.InventoryEvidence(old.Route.Host, final.ObservedAt)
		if !ok {
			return nil, ErrUnproven
		}
		if deadline.Before(view.ExpiresAt) {
			view.ExpiresAt = deadline
		}
		result = append(result, view)
	}
	slices.SortFunc(result, func(a, b hostidentity.HostInventoryEvidence) int {
		if a.NodeUID < b.NodeUID {
			return -1
		}
		if a.NodeUID > b.NodeUID {
			return 1
		}
		return 0
	})
	if ctx.Err() != nil {
		return nil, ErrUnproven
	}
	return result, nil
}

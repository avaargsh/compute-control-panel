package pd

import (
	"context"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// PoolHostRoute is an independently authorized mapping, not a claim taken
// from a host or the signed inventory. The resolver must grant the entire
// pool binding, including the consumer project and physical cluster UID.
type PoolHostRoute struct {
	Pool InventoryPoolBinding
	Host hostidentity.ObservationScope
}

// PoolHostObservation binds a fresh authorized host read to that route.
type PoolHostObservation struct {
	Route   PoolHostRoute
	Receipt hostidentity.HostLivenessReceipt
}

// InventoryPoolHostAuthority carries independently resolved pool authority
// and a complete set of authorized host observations. Raw Hosts must be
// empty: only the receipt adapter may construct coverage on this path.
type InventoryPoolHostAuthority struct {
	Authority InventoryPoolAuthority
	Hosts     []PoolHostObservation
}

// ReadInventoryPoolViewWithHosts reuses the existing authority bracket and
// signed inventory verifier. Both reads must resolve fresh authority and
// receipts; this function owns per-call state only. A newer read timestamp
// is allowed, but identity changes and shorter deadlines fail closed.
// It never extends an initial observation's lifetime or grants capacity.
func ReadInventoryPoolViewWithHosts(ctx context.Context, binding InventoryPoolBinding,
	resolve func(context.Context, InventoryPoolBinding) (InventoryPoolHostAuthority, error),
	readEvidence func(context.Context, InventoryRevisionFence) (InventoryPoolEvidence, error),
	maxWindow time.Duration,
) (InventoryPoolView, error) {
	if resolve == nil {
		return InventoryPoolView{}, ErrUnproven
	}
	var initial map[string]PoolHostObservation
	var coverage []HostCoverage
	return ReadInventoryPoolView(ctx, binding, func(ctx context.Context, target InventoryPoolBinding) (InventoryPoolAuthority, error) {
		fail := func() (InventoryPoolAuthority, error) { return InventoryPoolAuthority{}, ErrUnproven }
		snapshot, err := resolve(ctx, target)
		if err != nil || ctx.Err() != nil {
			return fail()
		}
		a := snapshot.Authority
		if len(a.Hosts) != 0 || len(snapshot.Hosts) > 65536 {
			return fail()
		}
		current := make(map[string]PoolHostObservation, len(snapshot.Hosts))
		projected := make([]HostCoverage, 0, len(snapshot.Hosts))
		for _, observation := range snapshot.Hosts {
			r := observation.Route
			if r.Pool != target || !r.Host.Valid() || r.Host.TenantID != target.Scope.Tenant ||
				r.Host.ProviderID != target.ProviderID {
				return fail()
			}
			if _, duplicate := current[r.Host.NodeUID]; duplicate {
				return fail()
			}
			observed, expires, ok := observation.Receipt.Window(r.Host, a.ObservedAt)
			if !ok {
				return fail()
			}
			if initial != nil {
				old, found := initial[r.Host.NodeUID]
				if !found || old.Route != r {
					return fail()
				}
				receipt, valid := hostidentity.RecheckHostLivenessReceipt(r.Host, old.Receipt, observation.Receipt, a.ObservedAt)
				if !valid {
					return fail()
				}
				observed, expires, ok = receipt.Window(r.Host, a.ObservedAt)
				if !ok {
					return fail()
				}
			}
			current[r.Host.NodeUID] = observation
			projected = append(projected, HostCoverage{
				Tenant: target.Scope.Tenant, Project: target.Scope.Project, ProviderID: target.ProviderID,
				ClusterUID: target.ClusterUID, NodeUID: r.Host.NodeUID, ObservedAt: observed, ExpiresAt: expires,
			})
		}
		if initial == nil {
			initial = current
			coverage = projected
		} else if len(current) != len(initial) {
			return fail()
		}
		// The existing strict authority equality check rejects any shortened
		// expiry. Do not replace it with a later deadline or new coverage.
		a.Hosts = projected
		if len(coverage) != len(projected) {
			return fail()
		}
		return a, nil
	}, readEvidence, maxWindow)
}

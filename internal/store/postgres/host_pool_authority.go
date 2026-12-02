package postgres

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

type poolHostBinding struct {
	Binding  hostidentity.Binding
	NodeName string
}

func (r *PoolGrantReader) readPoolHostRoutes(ctx context.Context, grant pd.PoolGrantSnapshot) ([]poolHostBinding, error) {
	b := pd.InventoryPoolBinding{Scope: grant.Fence.Scope, ProviderID: grant.Fence.ProviderID, ClusterUID: grant.Fence.ClusterUID}
	if r == nil || r.db == nil || ctx == nil || ctx.Err() != nil || !grant.ValidFor(b) {
		return nil, ErrPoolGrantDenied
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT host_id,provider_id,cluster_scope,node_uid,subject,node_name
		FROM public.compute_pool_host_routes($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
	`, grant.Subject, b.Scope.Tenant, b.Scope.Project, b.Scope.Pool, b.ProviderID, b.ClusterUID,
		b.Scope.Model, b.Scope.GPU, b.Scope.Shape, b.Scope.Fabric, grant.GrantID)
	if err != nil {
		return nil, ErrPoolGrantDenied
	}
	defer rows.Close()
	var routes []poolHostBinding
	nodes := make(map[string]bool)
	for rows.Next() {
		var route poolHostBinding
		h := &route.Binding
		if err := rows.Scan(&h.HostID, &h.ProviderID, &h.ClusterScope, &h.NodeUID, &h.Subject, &route.NodeName); err != nil {
			return nil, ErrPoolGrantDenied
		}
		if len(routes) >= 256 || !validHostSessionBinding(*h) || h.ProviderID != b.ProviderID ||
			h.ClusterScope != grant.ClusterScope || nodes[h.NodeUID] || !validHostSessionIdentity(route.NodeName, 253) {
			return nil, ErrPoolGrantDenied
		}
		nodes[h.NodeUID] = true
		routes = append(routes, route)
	}
	if rows.Err() != nil || ctx.Err() != nil {
		return nil, ErrPoolGrantDenied
	}
	return routes, nil
}

// NewPoolHostAuthorityResolver assembles the existing restricted signer and
// Host Observer paths. The Lease reader must be independently pinned to the
// actual authorized cluster, never constructed from inventory evidence.
// All configured host routes must corroborate; there is no raw-table fallback.
func NewPoolHostAuthorityResolver(grants *PoolGrantReader, observer *sql.DB, reader boundNodeLeaseReader,
	heartbeatAge, leaseAge, observationAge time.Duration,
) (func(context.Context, pd.PoolGrantSnapshot) (pd.InventoryPoolHostAuthority, error), error) {
	if grants == nil || grants.db == nil || observer == nil || reader == nil ||
		heartbeatAge <= 0 || leaseAge <= 0 || observationAge <= 0 || observationAge > 30*time.Second {
		return nil, ErrPoolGrantDenied
	}
	return func(ctx context.Context, grant pd.PoolGrantSnapshot) (pd.InventoryPoolHostAuthority, error) {
		fail := func() (pd.InventoryPoolHostAuthority, error) {
			return pd.InventoryPoolHostAuthority{}, ErrPoolGrantDenied
		}
		routes, err := grants.readPoolHostRoutes(ctx, grant)
		if err != nil {
			return fail()
		}
		b := pd.InventoryPoolBinding{Scope: grant.Fence.Scope, ProviderID: grant.Fence.ProviderID, ClusterUID: grant.Fence.ClusterUID}
		hosts := make([]pd.PoolHostObservation, 0, len(routes))
		for _, route := range routes {
			h := route.Binding
			live, err := observeRestrictedHostLiveness(ctx, observer, b.Scope.Tenant, h, b.Scope.Project, route.NodeName, reader, heartbeatAge, leaseAge, observationAge)
			if err != nil {
				return fail()
			}
			receipt, ok := live.Receipt()
			if !ok {
				return fail()
			}
			scope := hostidentity.ObservationScope{TenantID: b.Scope.Tenant, HostID: h.HostID, ProviderID: h.ProviderID, ClusterScope: h.ClusterScope, NodeUID: h.NodeUID}
			hosts = append(hosts, pd.PoolHostObservation{Route: pd.PoolHostRoute{Pool: b, Host: scope}, Receipt: receipt})
		}
		// Use the database authority clock after observations, not a caller
		// timestamp. The outer PD bracket repeats the complete resolution.
		authority, err := grants.ReadPoolSourceAuthority(ctx, grant)
		if err != nil {
			return fail()
		}
		after, err := grants.readPoolHostRoutes(ctx, grant)
		if err != nil || !slices.Equal(routes, after) {
			return fail()
		}
		for _, host := range hosts {
			if _, _, ok := host.Receipt.Window(host.Route.Host, authority.ObservedAt); !ok {
				return fail()
			}
		}
		return pd.InventoryPoolHostAuthority{Authority: authority, Hosts: hosts}, nil
	}, nil
}

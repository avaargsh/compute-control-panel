package postgres

import (
	"context"
	"database/sql"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

type boundNodeLeaseReader interface {
	ObserveBoundNodeLease(context.Context, hostidentity.ObservationScope, []string, string, time.Duration) (hostidentity.NodeLeaseEvidence, error)
}

// observeHostLiveness joins the existing read-only sources. All identity and
// route inputs must be resolved by a trusted authorized deployment caller.
// No HTTP handler or database observer grant is supplied here.
func (r *Repository) observeHostLiveness(ctx context.Context, tenant string, binding hostidentity.Binding, project, nodeName string, reader boundNodeLeaseReader, heartbeatAge, leaseAge, observationAge time.Duration) (hostidentity.HostLiveness, error) {
	if ctx == nil || r == nil || r.db == nil || reader == nil ||
		!validHostSessionBinding(binding) || !validHostSessionIdentity(tenant, 256) ||
		!validHostSessionIdentity(project, 256) || !validHostSessionIdentity(nodeName, 253) ||
		heartbeatAge <= 0 || leaseAge <= 0 {
		return hostidentity.HostLiveness{}, ErrHostSessionInvalid
	}
	scope := hostidentity.ObservationScope{
		TenantID: tenant, HostID: binding.HostID, ProviderID: binding.ProviderID,
		ClusterScope: binding.ClusterScope, NodeUID: binding.NodeUID,
	}
	return observeHostLivenessWithReader(ctx, scope, project, nodeName, reader, leaseAge, observationAge,
		func(ctx context.Context) (hostidentity.HeartbeatObservation, error) {
			return r.readHostHeartbeatFreshness(ctx, tenant, binding, heartbeatAge)
		})
}

// observeRestrictedHostLiveness uses the candidate execute-only observer
// connection. It has no privileged-read fallback and remains unmounted.
func observeRestrictedHostLiveness(ctx context.Context, observer *sql.DB, tenant string, binding hostidentity.Binding, project, nodeName string, reader boundNodeLeaseReader, heartbeatAge, leaseAge, observationAge time.Duration) (hostidentity.HostLiveness, error) {
	if ctx == nil || observer == nil || reader == nil ||
		!validHostSessionBinding(binding) || !validHostSessionIdentity(tenant, 256) ||
		!validHostSessionIdentity(project, 256) || !validHostSessionIdentity(nodeName, 253) ||
		heartbeatAge <= 0 || leaseAge <= 0 {
		return hostidentity.HostLiveness{}, ErrHostSessionInvalid
	}
	scope := hostidentity.ObservationScope{
		TenantID: tenant, HostID: binding.HostID, ProviderID: binding.ProviderID,
		ClusterScope: binding.ClusterScope, NodeUID: binding.NodeUID,
	}
	return observeHostLivenessWithReader(ctx, scope, project, nodeName, reader, leaseAge, observationAge,
		func(ctx context.Context) (hostidentity.HeartbeatObservation, error) {
			return readRestrictedHostHeartbeat(ctx, observer, tenant, binding, heartbeatAge)
		})
}

func observeHostLivenessWithReader(ctx context.Context, scope hostidentity.ObservationScope, project, nodeName string, reader boundNodeLeaseReader, leaseAge, observationAge time.Duration, read func(context.Context) (hostidentity.HeartbeatObservation, error)) (hostidentity.HostLiveness, error) {
	return hostidentity.ObserveHostLiveness(ctx, scope, read,
		func(ctx context.Context) (hostidentity.NodeLeaseEvidence, error) {
			return reader.ObserveBoundNodeLease(ctx, scope, []string{project}, nodeName, leaseAge)
		}, observationAge)
}

package httpapi

import (
	"context"
	"errors"

	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// DRAHistoricalEvidenceRoute is provisioned by trusted deployment config,
// never the HTTP caller. Each route pins a tenant, Provider, cluster and
// namespace to its own authorized evidence stores and Kubernetes reader.
// VerifyHistory must independently authenticate the collected historical
// evidence and provider observation; comparing caller-controlled labels or
// unkeyed digests alone is not source attestation.
type DRAHistoricalEvidenceRoute struct {
	TenantID      string
	ProviderID    string
	ClusterID     string
	Namespace     string
	Bindings      *provider.PostgresKueueJobBindingStore
	Operations    *postgres.Repository
	Kubernetes    *provider.KubernetesObservationReader
	VerifyHistory func(context.Context, provider.KueuePreDeleteDRASnapshot, provider.KueueQueueBindingEvidence, postgres.HistoricalReleaseOperations) error
}

type draHistoricalRouteKey struct {
	tenant, provider, cluster, namespace string
}

// DurableDRAHistoricalResolver joins independently loaded evidence only.
// Its method must be called after signed-envelope verification, source
// authorization and current registry lookup. It does not mount an endpoint,
// attest a driver, or commit Allocation RELEASED or cost FINAL.
type DurableDRAHistoricalResolver struct {
	routes map[draHistoricalRouteKey]DRAHistoricalEvidenceRoute
}

func NewDurableDRAHistoricalResolver(routes []DRAHistoricalEvidenceRoute) (*DurableDRAHistoricalResolver, error) {
	if len(routes) == 0 {
		return nil, errors.New("DRA historical resolver requires explicit evidence routes")
	}
	r := &DurableDRAHistoricalResolver{routes: make(map[draHistoricalRouteKey]DRAHistoricalEvidenceRoute, len(routes))}
	for _, route := range routes {
		if !validProviderManageLabel(route.TenantID) || !validDRAReceiptProviderID(route.ProviderID) ||
			!validProviderManageID(route.ClusterID) || !validProviderManageLabel(route.Namespace) ||
			route.Bindings == nil || route.Operations == nil || route.Kubernetes == nil || route.VerifyHistory == nil {
			return nil, errors.New("DRA historical resolver requires a complete trusted evidence route")
		}
		key := draHistoricalRouteKey{route.TenantID, route.ProviderID, route.ClusterID, route.Namespace}
		if _, found := r.routes[key]; found {
			return nil, errors.New("duplicate DRA historical evidence route")
		}
		r.routes[key] = route
	}
	return r, nil
}

func (r *DurableDRAHistoricalResolver) ResolveDRAReceiptEvidence(ctx context.Context, principal WorkloadPrincipal, providerID string, event provider.DRAUnprepareEvent) (provider.ReleaseEvidenceCandidate, error) {
	var zero provider.ReleaseEvidenceCandidate
	if r == nil || ctx == nil || !validWorkloadPrincipal(principal) || principal.Service != "dra-node-driver" {
		return zero, provider.ErrDRAReceiptSourceUntrusted
	}
	route, ok := r.routes[draHistoricalRouteKey{principal.TenantID, providerID, event.ClusterID, event.ClaimNamespace}]
	if !ok {
		return zero, provider.ErrDRAReceiptSourceUntrusted
	}
	return provider.ResolveDRAHistoricalCandidate(ctx, principal.TenantID, providerID, event,
		route.Bindings.GetPreDeleteDRASnapshotForReceipt,
		func(ctx context.Context, pin provider.KueuePreDeleteDRASnapshot) (provider.ReleaseEvidenceCandidate, error) {
			queue, found, err := route.Bindings.GetPreDeleteQueueHistory(ctx, pin)
			if err != nil {
				return zero, err
			}
			if !found {
				return zero, provider.ErrUncorrelatedDRAUnprepare
			}
			ops, err := route.Operations.ReadHistoricalReleaseOperations(ctx, pin)
			if err != nil {
				return zero, err
			}
			if err := route.VerifyHistory(ctx, pin, queue, ops); err != nil {
				return zero, err
			}
			candidate, err := provider.AssembleDRAHistoricalCandidate(pin, queue, ops.Create, ops.Delete, ops.Absence.Observation)
			if err != nil {
				return zero, err
			}
			return route.Kubernetes.ObserveBoundKubernetesReleaseEvidence(ctx, candidate)
		})
}

var _ DRAReceiptEvidenceResolver = (*DurableDRAHistoricalResolver)(nil)

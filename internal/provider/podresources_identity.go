package provider

import (
	"context"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

// CollectScopedPodResources reuses the existing pinned read-only API reader.
// The Node, expected UID and namespace must be supplied by trusted deployment
// configuration, never browser or tenant input. This does not grant RBAC,
// authenticate a local socket as a Node, or authorize an allocation.
func (r *KubernetesObservationReader) CollectScopedPodResources(ctx context.Context, reader gpuobservation.PodResourcesReader, nodeName, expectedNodeUID, namespace string, maxWindow time.Duration) (gpuobservation.CorrelatedObservation, error) {
	if r == nil {
		return gpuobservation.CorrelatedObservation{}, ErrInvalidKueueObservation
	}
	return gpuobservation.CollectScopedIdentity(ctx, r.read, reader, nodeName, expectedNodeUID, namespace, maxWindow)
}

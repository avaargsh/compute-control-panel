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

// CollectNodeNVIDIAComparison reuses the same origin-pinned read-only API
// reader and requires only GET on the named Node. It is not proof that the
// local executables ran on that Node; establish that deployment binding first.
func (r *KubernetesObservationReader) CollectNodeNVIDIAComparison(ctx context.Context, nodeName, nodeUID, probe, smi string, expected []string) (gpuobservation.NodeNVIDIAComparison, error) {
	if r == nil {
		return gpuobservation.NodeNVIDIAComparison{}, ErrInvalidKueueObservation
	}
	return gpuobservation.CollectNodeNVIDIAComparison(ctx, r.read, nodeName, nodeUID, probe, smi, expected)
}

// CollectScopedNodeGPUObservation uses the same origin-pinned GET client and
// local PodResources reader for the scoped native and reference collection.
func (r *KubernetesObservationReader) CollectScopedNodeGPUObservation(ctx context.Context, reader gpuobservation.PodResourcesReader, cfg gpuobservation.ScopedNodeGPUConfig) (gpuobservation.ScopedNodeGPUObservation, error) {
	if r == nil {
		return gpuobservation.ScopedNodeGPUObservation{}, ErrInvalidKueueObservation
	}
	return gpuobservation.CollectScopedNodeGPUObservation(ctx, r.read, reader, cfg)
}

// CollectNodeNVIDIACapabilities uses the same origin-pinned GET-only reader
// and the existing multi-source Node bracket. It creates no asset authority.
func (r *KubernetesObservationReader) CollectNodeNVIDIACapabilities(ctx context.Context, nodeName, nodeUID, probe, smi string, expected []string, maxAge time.Duration) (gpuobservation.NodeNVIDIACapabilityObservation, error) {
	if r == nil {
		return gpuobservation.NodeNVIDIACapabilityObservation{}, ErrInvalidKueueObservation
	}
	return gpuobservation.CollectNodeNVIDIACapabilities(ctx, r.read, nodeName, nodeUID, probe, smi, expected, maxAge)
}

package gpuobservation

import (
	"context"
	"errors"
	"time"
)

// ScopedNodeGPUConfig comes from one trusted local deployment. The operator
// establishes the physical host, the bound API Node, the kubelet socket and
// the independently maintained native UUID set. The namespace is not a
// browser filter. The UUID slice is borrowed only for the synchronous call.
type ScopedNodeGPUConfig struct {
	NodeName, NodeUID, Namespace string
	Probe, SMI                   string
	ExpectedUUIDs                []string
}

// ScopedNodeGPUObservation places native readings and positive kubelet
// references in one identity bracket. It does not map opaque plugin IDs to
// physical UUIDs, resolve DRA claim UIDs, attest the host, or authorize capacity.
type ScopedNodeGPUObservation struct {
	NodeName   string                `json:"node_name"`
	Native     NVIDIAComparison      `json:"native"`
	References CorrelatedObservation `json:"references"`
}

// CollectScopedNodeGPUObservation reads Node and scoped Pods, then native
// readings and the kubelet List, then Node and scoped Pods again. The shared
// identity bracket rejects revision drift and filters foreign owners. No
// partial result is returned if any phase fails.
func CollectScopedNodeGPUObservation(ctx context.Context, read IdentityJSONReader, reader PodResourcesReader, cfg ScopedNodeGPUConfig) (ScopedNodeGPUObservation, error) {
	if err := validateNVIDIAComparisonConfig(cfg.Probe, cfg.SMI, cfg.ExpectedUUIDs); err != nil {
		return ScopedNodeGPUObservation{}, MarkFailure(FailureLocalConfig, err)
	}
	var native NVIDIAComparison
	refs, err := collectScopedIdentity(ctx, read, reader, cfg.NodeName, cfg.NodeUID, cfg.Namespace, 30*time.Second,
		func(ctx context.Context, beforeFinished time.Time) error {
			observed, err := CollectNVIDIAComparison(ctx, cfg.Probe, cfg.SMI, cfg.ExpectedUUIDs)
			if err != nil {
				return err
			}
			if observed.NVML.StartedAt.Before(beforeFinished) {
				return MarkFailure(FailureConflict, errors.New("native observation outside scoped identity bracket"))
			}
			native = observed
			return nil
		})
	if err != nil {
		return ScopedNodeGPUObservation{}, err
	}
	if refs.Snapshot.StartedAt.Before(native.SMI.FinishedAt) {
		return ScopedNodeGPUObservation{}, MarkFailure(FailureConflict, errors.New("kubelet observation precedes native observation"))
	}
	return ScopedNodeGPUObservation{NodeName: cfg.NodeName, Native: native, References: refs}, nil
}

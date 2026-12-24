package gpuobservation

import (
	"context"
	"errors"
	"time"
)

// NodeNVIDIACapabilityObservation retains two source-specific projections in
// one stable API Node bracket. The outer expiry bounds the entire collection,
// including identity reads. Neither source is promoted to trusted hardware
// evidence, and Node UID/revision are not a tenant or host attestation.
// The operator must bind the local host, expected native UUIDs and API origin.
type NodeNVIDIACapabilityObservation struct {
	NodeName            string                           `json:"node_name"`
	NodeUID             string                           `json:"node_uid"`
	NodeResourceVersion string                           `json:"node_resource_version"`
	StartedAt           time.Time                        `json:"started_at"`
	FinishedAt          time.Time                        `json:"finished_at"`
	ExpiresAt           time.Time                        `json:"expires_at"`
	NVML                AcceleratorCapabilityObservation `json:"nvml"`
	Metadata            AcceleratorCapabilityObservation `json:"metadata"`
}

// CollectNodeNVIDIACapabilities reuses the existing Node and dual-source
// identity checks, then collects SMI metadata before the final Node read.
// No partially matched or expired observation is returned. It does not
// register assets, attest hardware, authorize capacity or resolve allocations.
func CollectNodeNVIDIACapabilities(ctx context.Context, read IdentityJSONReader, nodeName, nodeUID, probe, smi string, expected []string, maxAge time.Duration) (NodeNVIDIACapabilityObservation, error) {
	if ctx == nil || maxAge <= 0 || maxAge > 30*time.Second {
		return NodeNVIDIACapabilityObservation{}, MarkFailure(FailureLocalConfig, errors.New("invalid Node capability collection configuration"))
	}
	want, err := expectedGPUUUIDSet(expected)
	if err != nil {
		return NodeNVIDIACapabilityObservation{}, MarkFailure(FailureLocalConfig, err)
	}
	canonical := make([]string, 0, len(want))
	for id := range want {
		canonical = append(canonical, id)
	}
	ctx, cancel := context.WithTimeout(ctx, maxAge)
	defer cancel()
	var metadata AcceleratorCapabilityObservation
	node, err := collectNodeNVIDIAComparison(ctx, read, nodeName, nodeUID, probe, smi, canonical,
		func(ctx context.Context, comparison NVIDIAComparison) (time.Time, error) {
			observed, err := CollectNVIDIAMetadataCapabilities(ctx, smi, canonical, maxAge)
			if err != nil {
				return time.Time{}, MarkFailure(FailureSMI, err)
			}
			if observed.StartedAt.Before(comparison.SMI.FinishedAt) {
				return time.Time{}, MarkFailure(FailureConflict, errors.New("metadata precedes native comparison"))
			}
			metadata = observed
			return observed.FinishedAt, nil
		})
	if err != nil {
		return NodeNVIDIACapabilityObservation{}, err
	}
	now := time.Now().UTC()
	native, err := ProjectNVMLCapabilities(now, maxAge, canonical, node.Comparison.NVML)
	if err != nil {
		return NodeNVIDIACapabilityObservation{}, MarkFailure(FailureConflict, err)
	}
	expires := node.StartedAt.Add(maxAge)
	if err := ctx.Err(); err != nil {
		return NodeNVIDIACapabilityObservation{}, err
	}
	now = time.Now().UTC()
	if now.Before(node.FinishedAt) || !now.Before(expires) {
		return NodeNVIDIACapabilityObservation{}, MarkFailure(FailureConflict, errors.New("expired or reversed Node capability observation"))
	}
	return NodeNVIDIACapabilityObservation{
		NodeName: node.NodeName, NodeUID: node.NodeUID, NodeResourceVersion: node.NodeResourceVersion,
		StartedAt: node.StartedAt, FinishedAt: node.FinishedAt, ExpiresAt: expires,
		NVML: native, Metadata: metadata,
	}, nil
}

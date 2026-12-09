package gpuobservation

import (
	"context"
	"errors"
	"time"
)

// NodeNVIDIAComparison associates raw GPU observations with a stable API Node
// identity. The operator must independently bind the local host and physical
// GPU UUIDs to that Node and API origin. This is not local host attestation.
type NodeNVIDIAComparison struct {
	NodeName            string           `json:"node_name"`
	NodeUID             string           `json:"node_uid"`
	NodeResourceVersion string           `json:"node_resource_version"`
	StartedAt           time.Time        `json:"started_at"`
	FinishedAt          time.Time        `json:"finished_at"`
	Comparison          NVIDIAComparison `json:"comparison"`
}

// CollectNodeNVIDIAComparison brackets the existing dual-source comparison
// with two authenticated GETs of the same UID/revision. It rejects replacement,
// deletion, revision drift or API errors and returns no partial result.
func CollectNodeNVIDIAComparison(ctx context.Context, read IdentityJSONReader, nodeName, nodeUID, probe, smi string, expected []string) (NodeNVIDIAComparison, error) {
	return collectNodeNVIDIAComparison(ctx, read, nodeName, nodeUID, probe, smi, expected, nil)
}

// afterNative optionally collects another source inside the same identity
// bracket. Its returned finish time must follow the dual-source collection.
func collectNodeNVIDIAComparison(ctx context.Context, read IdentityJSONReader, nodeName, nodeUID, probe, smi string, expected []string, afterNative func(context.Context, NVIDIAComparison) (time.Time, error)) (NodeNVIDIAComparison, error) {
	if ctx == nil {
		return NodeNVIDIAComparison{}, MarkFailure(FailureLocalConfig, errors.New("missing observation context"))
	}
	if err := validateNVIDIAComparisonConfig(probe, smi, expected); err != nil {
		return NodeNVIDIAComparison{}, MarkFailure(FailureLocalConfig, err)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	start := time.Now().UTC()
	before, err := readPinnedNodeIdentity(ctx, read, nodeName, nodeUID)
	if err != nil {
		return NodeNVIDIAComparison{}, MarkFailure(FailureIdentityBefore, err)
	}
	beforeFinished := time.Now().UTC()
	comparison, err := CollectNVIDIAComparison(ctx, probe, smi, expected)
	if err != nil {
		return NodeNVIDIAComparison{}, err
	}
	lastFinished := comparison.SMI.FinishedAt
	if afterNative != nil {
		lastFinished, err = afterNative(ctx, comparison)
		if err != nil {
			return NodeNVIDIAComparison{}, err
		}
		if lastFinished.Before(comparison.SMI.FinishedAt) {
			return NodeNVIDIAComparison{}, MarkFailure(FailureConflict, errors.New("additional observation clock reversed"))
		}
	}
	afterStarted := time.Now().UTC()
	after, err := readPinnedNodeIdentity(ctx, read, nodeName, nodeUID)
	if err != nil {
		return NodeNVIDIAComparison{}, MarkFailure(FailureIdentityAfter, err)
	}
	finish := time.Now().UTC()
	if err := ctx.Err(); err != nil {
		return NodeNVIDIAComparison{}, err
	}
	if before.ResourceVersion != after.ResourceVersion || beforeFinished.Before(start) ||
		comparison.NVML.StartedAt.Before(beforeFinished) || afterStarted.Before(lastFinished) ||
		finish.Before(afterStarted) || finish.Sub(start) > 30*time.Second {
		return NodeNVIDIAComparison{}, MarkFailure(FailureConflict, errors.New("unstable Node revision or collection interval"))
	}
	return NodeNVIDIAComparison{
		NodeName: nodeName, NodeUID: nodeUID, NodeResourceVersion: after.ResourceVersion,
		StartedAt: start, FinishedAt: finish, Comparison: comparison,
	}, nil
}

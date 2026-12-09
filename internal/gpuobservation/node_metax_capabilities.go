package gpuobservation

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"
)

// MetaXDeviceBinding is an independently recorded, host-local device tuple.
// Index and model are not identity. An explicit PF may have no UUID; its BDF
// is only a local locator, not a durable device identity.
type MetaXDeviceBinding struct {
	PCIBDF, Function, UUID string
}

// NodeMetaXCapabilityObservation associates list-only capabilities with a
// stable API Node and independent expected tuples. It remains unsigned and
// does not attest the local host, establish physical identity or authorize
// capacity. The operator must independently bind the host and API origin.
type NodeMetaXCapabilityObservation struct {
	NodeName            string                           `json:"node_name"`
	NodeUID             string                           `json:"node_uid"`
	NodeResourceVersion string                           `json:"node_resource_version"`
	StartedAt           time.Time                        `json:"started_at"`
	FinishedAt          time.Time                        `json:"finished_at"`
	ExpiresAt           time.Time                        `json:"expires_at"`
	Capabilities        AcceleratorCapabilityObservation `json:"capabilities"`
}

func expectedMetaXBindings(expected []MetaXDeviceBinding) (map[string]MetaXDeviceBinding, error) {
	invalid := errors.New("invalid independent MetaX device bindings")
	if len(expected) == 0 || len(expected) > maxDevices {
		return nil, invalid
	}
	byBDF := make(map[string]MetaXDeviceBinding, len(expected))
	uuids := make(map[string]bool, len(expected))
	for _, d := range expected {
		if !metaXBDF.MatchString(d.PCIBDF) || d.PCIBDF != strings.ToLower(d.PCIBDF) ||
			(d.Function != "PF" && d.Function != "VF" && d.Function != "UNKNOWN") || (d.UUID == "" && d.Function != "PF") {
			return nil, invalid
		}
		if _, exists := byBDF[d.PCIBDF]; exists {
			return nil, invalid
		}
		if d.UUID != "" {
			id, err := reportedGPUIdentity("metax", d.UUID)
			if err != nil || id.UUID != d.UUID || uuids[d.UUID] {
				return nil, invalid
			}
			uuids[d.UUID] = true
		}
		byBDF[d.PCIBDF] = d
	}
	return byBDF, nil
}

// CollectNodeMetaXCapabilities reuses the existing pinned Node GET checks and
// bounded MetaX list collector. An exact expected tuple set is required, not
// merely matching counts. No partial or expired projection is returned.
func CollectNodeMetaXCapabilities(ctx context.Context, read IdentityJSONReader, nodeName, nodeUID, executable string, expected []MetaXDeviceBinding, maxAge time.Duration) (NodeMetaXCapabilityObservation, error) {
	if ctx == nil || read == nil || !identityDNSName(nodeName) || !validObservationID(nodeUID) || !filepath.IsAbs(executable) || filepath.Clean(executable) != executable || maxAge <= 0 || maxAge > 30*time.Second {
		return NodeMetaXCapabilityObservation{}, MarkFailure(FailureLocalConfig, errors.New("invalid MetaX Node collection configuration"))
	}
	want, err := expectedMetaXBindings(expected)
	if err != nil {
		return NodeMetaXCapabilityObservation{}, MarkFailure(FailureLocalConfig, err)
	}
	ctx, cancel := context.WithTimeout(ctx, maxAge)
	defer cancel()
	start := time.Now().UTC()
	before, err := readPinnedNodeIdentity(ctx, read, nodeName, nodeUID)
	if err != nil {
		return NodeMetaXCapabilityObservation{}, MarkFailure(FailureIdentityBefore, err)
	}
	beforeFinished := time.Now().UTC()
	snapshot, err := CollectMetaXSMIList(ctx, executable)
	if err != nil {
		return NodeMetaXCapabilityObservation{}, MarkFailure(FailureMetaXSMI, err)
	}
	conflict := func() (NodeMetaXCapabilityObservation, error) {
		return NodeMetaXCapabilityObservation{}, MarkFailure(FailureConflict, errors.New("unstable MetaX device set, Node revision or collection interval"))
	}
	if len(snapshot.Devices) != len(want) || beforeFinished.Before(start) || snapshot.StartedAt.Before(beforeFinished) {
		return conflict()
	}
	for _, d := range snapshot.Devices {
		if want[d.PCIBDF] != (MetaXDeviceBinding{PCIBDF: d.PCIBDF, Function: d.Function, UUID: d.UUID}) {
			return conflict()
		}
	}
	afterStarted := time.Now().UTC()
	after, err := readPinnedNodeIdentity(ctx, read, nodeName, nodeUID)
	if err != nil {
		return NodeMetaXCapabilityObservation{}, MarkFailure(FailureIdentityAfter, err)
	}
	finish := time.Now().UTC()
	if before.ResourceVersion != after.ResourceVersion || afterStarted.Before(snapshot.FinishedAt) || finish.Before(afterStarted) {
		return conflict()
	}
	capabilities, err := ProjectMetaXCapabilities(finish, maxAge, snapshot)
	if err != nil {
		return conflict()
	}
	if err := ctx.Err(); err != nil {
		return NodeMetaXCapabilityObservation{}, err
	}
	expires := start.Add(maxAge)
	now := time.Now().UTC()
	if now.Before(finish) || !now.Before(expires) {
		return conflict()
	}
	return NodeMetaXCapabilityObservation{NodeName: nodeName, NodeUID: nodeUID, NodeResourceVersion: after.ResourceVersion,
		StartedAt: start, FinishedAt: finish, ExpiresAt: expires, Capabilities: capabilities}, nil
}

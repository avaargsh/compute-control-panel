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
// stable API Node and independent expected tuples. Optional status is a
// BDF-only correlation bracketed by two matching lists, not an atomic sample.
// Its board index is not a list index. It remains unsigned and
// does not attest the local host, establish physical identity or authorize
// capacity. The operator must independently bind the host and API origin.
type NodeMetaXCapabilityObservation struct {
	NodeName            string                            `json:"node_name"`
	NodeUID             string                            `json:"node_uid"`
	NodeResourceVersion string                            `json:"node_resource_version"`
	StartedAt           time.Time                         `json:"started_at"`
	FinishedAt          time.Time                         `json:"finished_at"`
	ExpiresAt           time.Time                         `json:"expires_at"`
	Capabilities        AcceleratorCapabilityObservation  `json:"capabilities"`
	Status              *MetaXStatusSnapshot              `json:"status,omitempty"`
	ListConfirmation    *AcceleratorCapabilityObservation `json:"list_confirmation,omitempty"`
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
	return collectNodeMetaXCapabilities(ctx, read, nodeName, nodeUID, executable, expected, maxAge, false)
}

// CollectNodeMetaXCapabilitiesWithStatus places status between two matching
// device lists within the existing Node bracket. Only equal BDF sets and
// unchanged list model/function/UUID and CLI version can be associated. A
// status row never acquires a UUID or proves that a PF represents a whole GPU.
func CollectNodeMetaXCapabilitiesWithStatus(ctx context.Context, read IdentityJSONReader, nodeName, nodeUID, executable string, expected []MetaXDeviceBinding, maxAge time.Duration) (NodeMetaXCapabilityObservation, error) {
	return collectNodeMetaXCapabilities(ctx, read, nodeName, nodeUID, executable, expected, maxAge, true)
}

func collectNodeMetaXCapabilities(ctx context.Context, read IdentityJSONReader, nodeName, nodeUID, executable string, expected []MetaXDeviceBinding, maxAge time.Duration, includeStatus bool) (NodeMetaXCapabilityObservation, error) {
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
	var status *MetaXStatusSnapshot
	var confirmation *MetaXListSnapshot
	lastFinished := snapshot.FinishedAt
	if includeStatus {
		observed, err := CollectMetaXSMIStatus(ctx, executable)
		if err != nil {
			return NodeMetaXCapabilityObservation{}, MarkFailure(FailureMetaXSMI, err)
		}
		if observed.SourceVersion != snapshot.SourceVersion || observed.StartedAt.Before(lastFinished) || len(observed.Devices) != len(want) {
			return conflict()
		}
		for _, d := range observed.Devices {
			if _, ok := want[d.PCIBDF]; !ok {
				return conflict()
			}
		}
		again, err := CollectMetaXSMIList(ctx, executable)
		if err != nil {
			return NodeMetaXCapabilityObservation{}, MarkFailure(FailureMetaXSMI, err)
		}
		if again.SourceVersion != snapshot.SourceVersion || again.StartedAt.Before(observed.FinishedAt) || len(again.Devices) != len(snapshot.Devices) {
			return conflict()
		}
		// BDF locates a function; indices are tool-local enumeration order.
		initial := make(map[string]MetaXListDevice, len(snapshot.Devices))
		for _, d := range snapshot.Devices {
			d.Index = 0
			initial[d.PCIBDF] = d
		}
		for _, d := range again.Devices {
			d.Index = 0
			if initial[d.PCIBDF] != d {
				return conflict()
			}
		}
		status, confirmation, lastFinished = &observed, &again, again.FinishedAt
	}
	afterStarted := time.Now().UTC()
	after, err := readPinnedNodeIdentity(ctx, read, nodeName, nodeUID)
	if err != nil {
		return NodeMetaXCapabilityObservation{}, MarkFailure(FailureIdentityAfter, err)
	}
	finish := time.Now().UTC()
	if before.ResourceVersion != after.ResourceVersion || afterStarted.Before(lastFinished) || finish.Before(afterStarted) {
		return conflict()
	}
	capabilities, err := ProjectMetaXCapabilities(finish, maxAge, snapshot)
	if err != nil {
		return conflict()
	}
	var projectedConfirmation *AcceleratorCapabilityObservation
	if confirmation != nil {
		projected, err := ProjectMetaXCapabilities(finish, maxAge, *confirmation)
		if err != nil {
			return conflict()
		}
		projectedConfirmation = &projected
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
		StartedAt: start, FinishedAt: finish, ExpiresAt: expires, Capabilities: capabilities, Status: status, ListConfirmation: projectedConfirmation}, nil
}

// MatchNodeMetaXCapabilityDevices rechecks a projected device set against
// independent bindings before a consumer publishes a matched-set claim.
// This checks typed records, not host attestation or physical GPU identity.
// Collection interval and freshness are checked separately by the consumer.
func MatchNodeMetaXCapabilityDevices(o NodeMetaXCapabilityObservation, expected []MetaXDeviceBinding) bool {
	want, err := expectedMetaXBindings(expected)
	if err != nil || !identityDNSName(o.NodeName) || !validObservationID(o.NodeUID) || !validObservationID(o.NodeResourceVersion) {
		return false
	}
	match := func(c AcceleratorCapabilityObservation) (map[string]string, bool) {
		if c.Schema != CapabilityObservationV0 || c.Authority != "UNSIGNED_LOCAL" || c.Vendor != "metax" || c.Source != "mx-smi/-L" || (c.SourceVersion != "2.2.6" && c.SourceVersion != "2.3.1") || len(c.Devices) != len(want) {
			return nil, false
		}
		models := make(map[string]string, len(want))
		for _, d := range c.Devices {
			binding, ok := want[d.PCIBDF]
			if !ok || models[d.PCIBDF] != "" || !metaXModel.MatchString(d.Model) || d.Function != binding.Function || d.TotalMemoryBytes != nil || d.DriverVersion != "" {
				return nil, false
			}
			if binding.UUID == "" {
				if d.Identity != nil {
					return nil, false
				}
			} else if d.Identity == nil || *d.Identity != (ReportedGPUIdentity{Vendor: "metax", UUID: binding.UUID}) {
				return nil, false
			}
			models[d.PCIBDF] = d.Model
		}
		return models, true
	}
	initial, ok := match(o.Capabilities)
	if !ok || (o.Status == nil) != (o.ListConfirmation == nil) {
		return false
	}
	if o.Status == nil {
		return true
	}
	confirmed, ok := match(*o.ListConfirmation)
	if !ok || o.ListConfirmation.SourceVersion != o.Capabilities.SourceVersion || o.Status.SourceVersion != o.Capabilities.SourceVersion || len(o.Status.Devices) != len(want) || o.Status.DriverVersion == "" {
		return false
	}
	for bdf, model := range initial {
		if confirmed[bdf] != model {
			return false
		}
	}
	seen := make(map[string]bool, len(want))
	indices := make(map[uint32]bool, len(want))
	for _, d := range o.Status.Devices {
		if initial[d.PCIBDF] == "" || seen[d.PCIBDF] || indices[d.Index] || d.TotalBytes == 0 || d.UsedBytes > d.TotalBytes {
			return false
		}
		seen[d.PCIBDF], indices[d.Index] = true, true
	}
	return true
}

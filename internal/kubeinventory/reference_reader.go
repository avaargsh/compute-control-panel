package kubeinventory

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
	"github.com/avaargsh/compute-control-panel/internal/observation"
)

// NodeReferenceBinding is provisioned by the operator, never by a Console
// request. The source must be the local kubelet for this pinned Node and
// cluster: PodResources itself carries no cluster or Node identity.
type NodeReferenceBinding struct {
	NodeName  string
	NodeUID   string
	Namespace string
}

// NodeReferenceReader has no HTTP route and cannot grant capacity. The
// Kubernetes credential needs only get on the pinned Node and list on Pods
// in the bound namespace. It does not need cluster-wide list on Nodes or Pods.
type NodeReferenceReader struct {
	kube    *Reader
	binding NodeReferenceBinding
	source  gpuobservation.PodResourcesReader
}

// NewNodeReferenceReader binds exactly one tenant/project to a namespace, an
// API origin/CA and an operator-provisioned local PodResources source.
func NewNodeReferenceReader(cfg Config, binding NodeReferenceBinding, source gpuobservation.PodResourcesReader) (*NodeReferenceReader, error) {
	kube, err := NewReader(cfg)
	if err != nil {
		return nil, err
	}
	return newNodeReferenceReader(kube, binding, source)
}

func newNodeReferenceReader(kube *Reader, binding NodeReferenceBinding, source gpuobservation.PodResourcesReader) (*NodeReferenceReader, error) {
	if source == nil || !gpuobservation.ValidIdentityScope(binding.NodeName, binding.NodeUID, binding.Namespace) {
		return nil, ErrScope
	}
	return &NodeReferenceReader{kube: kube, binding: binding, source: source}, nil
}

// Read accepts only authenticated, independently authorized tenant/project
// claims. A resource filter can select only an administrator-allowed name.
// Counts are never returned for an incomplete or rejected collection.
func (r *NodeReferenceReader) Read(ctx context.Context, tenantID string, projects []string, resourceName string) (gpuobservation.NodeReferenceSummary, error) {
	unknown := gpuobservation.NodeReferenceSummary{State: gpuobservation.ReferencesUnknown}
	if r == nil || r.kube == nil || tenantID != r.kube.tenantID ||
		!slices.Contains(projects, r.kube.projectID) || !slices.Contains(r.kube.names, resourceName) {
		return unknown, ErrScope
	}
	k := r.kube
	start := k.now().UTC()
	if start.IsZero() {
		return unknown, ErrInvalidResponse
	}
	nodePath := "/api/v1/nodes/" + r.binding.NodeName
	var n node
	read := func(ctx context.Context, path string, dst any) error {
		if path != nodePath {
			return k.readJSON(ctx, path, dst)
		}
		var raw json.RawMessage
		if err := k.readJSON(ctx, path, &raw); err != nil {
			return err
		}
		// Use the same Node response for status and identity. The collector
		// checks the second Node response against the first and the pinned UID.
		n = node{}
		if json.Unmarshal(raw, &n) != nil || json.Unmarshal(raw, dst) != nil {
			return ErrInvalidResponse
		}
		return nil
	}
	collected, err := gpuobservation.CollectScopedIdentity(ctx, read, r.source, r.binding.NodeName, r.binding.NodeUID, r.binding.Namespace, min(k.client.Timeout, k.ttl, 30*time.Second))
	if err != nil {
		return unknown, err
	}
	base := observation.Record{
		TenantID: k.tenantID, ProjectID: k.projectID,
		Resource: observation.ResourceRef{ClusterID: k.clusterID},
		Source:   nodeStatusSource, SourceRevision: n.Metadata.ResourceVersion,
		ObservedAt: start, ExpiresAt: start.Add(k.ttl),
	}
	record, err := nodeGPURecord(base, n, resourceName)
	if err != nil || record.Quantity == nil {
		return unknown, err
	}
	now := k.now().UTC()
	view, err := observation.Project(record, now)
	if err != nil {
		return unknown, err
	}
	return gpuobservation.SummarizeNodeReferences(view, &collected, k.clusterID, r.binding.Namespace, now, k.ttl), nil
}

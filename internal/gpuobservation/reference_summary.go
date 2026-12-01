package gpuobservation

import (
	"time"

	"github.com/avaargsh/compute-control-panel/internal/observation"
)

type ReferenceState string

const (
	ReferencesUnknown  ReferenceState = "UNKNOWN"
	ReferencesStale    ReferenceState = "STALE"
	ReferencesConflict ReferenceState = "CONFLICT"
	ReferencesMatched  ReferenceState = "MATCHED_REFERENCES"
)

// NodeReferenceSummary describes positive observed references, not physical
// devices or free capacity. A Claim may refer to no GPUs or multiple GPUs.
// Counts are absent unless scoped, fresh references were matched.
type NodeReferenceSummary struct {
	State  ReferenceState
	Counts *NodeReferenceCounts
}

type NodeReferenceCounts struct {
	SameResourcePluginReferences int
	NamespaceClaimReferences     int
}

// SummarizeNodeReferences is an unmounted read-only join. The caller must bind
// the inputs to the same authenticated cluster and authorize the namespace for
// the Console principal out of band. clusterID/namespace are trusted deployment
// bindings, never browser filters. No Pod, Claim, or device identifier leaves
// this summary, and no result can be used to infer FREE, release or capacity.
func SummarizeNodeReferences(node observation.View, collected *CorrelatedObservation, clusterID, namespace string, now time.Time, maxAge time.Duration) NodeReferenceSummary {
	out := NodeReferenceSummary{State: ReferencesUnknown}
	if collected == nil || node.Quantity == nil || node.Resource.Kind != "NodeGPUResource" ||
		node.Source != "kubernetes/core/v1/node.status" ||
		!validObservationID(collected.NodeUID) || !validObservationID(collected.NodeResourceVersion) ||
		!validObservationID(clusterID) || !identityDNSLabel.MatchString(namespace) || len(namespace) > 63 ||
		!validObservationID(node.Resource.NodeUID) || !validObservationID(node.Resource.ResourceVersion) ||
		!validObservationID(node.Quantity.ResourceName) || now.IsZero() || maxAge <= 0 {
		return out
	}
	if node.Resource.ClusterID != clusterID || collected.Namespace != namespace ||
		collected.NodeUID != node.Resource.NodeUID || collected.NodeResourceVersion != node.Resource.ResourceVersion {
		out.State = ReferencesConflict
		return out
	}
	s := collected.Snapshot
	if len(s.PluginAssignments) > maxPodResourceRecords || len(s.ClaimReferences) > maxPodResourceRecords-len(s.PluginAssignments) ||
		node.ObservedAt.IsZero() || node.ExpiresAt.IsZero() || !node.ExpiresAt.After(node.ObservedAt) ||
		s.StartedAt.IsZero() || s.FinishedAt.IsZero() || s.FinishedAt.Before(s.StartedAt) ||
		node.ObservedAt.After(now) || s.FinishedAt.After(now) {
		return out
	}
	if node.Status == observation.StatusStale || !now.Before(node.ExpiresAt) || now.Sub(s.StartedAt) >= maxAge {
		out.State = ReferencesStale
		return out
	}
	counts := NodeReferenceCounts{}
	for _, item := range s.PluginAssignments {
		if item.Namespace != namespace {
			return NodeReferenceSummary{State: ReferencesConflict}
		}
		if item.ResourceName == node.Quantity.ResourceName {
			counts.SameResourcePluginReferences++
		}
	}
	for _, item := range s.ClaimReferences {
		if item.Namespace != namespace || item.ClaimNamespace != namespace {
			return NodeReferenceSummary{State: ReferencesConflict}
		}
		counts.NamespaceClaimReferences++
	}
	// An empty scope or other resource names do not tell us anything about
	// usage of the requested resource. Do not emit an authoritative zero.
	if counts.SameResourcePluginReferences == 0 && counts.NamespaceClaimReferences == 0 {
		return out
	}
	return NodeReferenceSummary{State: ReferencesMatched, Counts: &counts}
}

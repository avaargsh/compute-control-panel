package gpuobservation

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// IdentityJSONReader must be an authenticated, origin-pinned, size-bounded
// GET-only Kubernetes reader configured by the operator, not by tenant input.
type IdentityJSONReader func(context.Context, string, any) error

// CorrelatedObservation contains positive references in exactly one namespace.
// It is never a complete node allocation snapshot or evidence of free capacity.
type CorrelatedObservation struct {
	Namespace, NodeUID, NodeResourceVersion string
	Snapshot                                PodResourceSnapshot
	Pods                                    []PodIdentity
}

var identityDNSLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

func identityDNSName(s string) bool {
	if len(s) == 0 || len(s) > 253 {
		return false
	}
	for _, p := range strings.Split(s, ".") {
		if len(p) > 63 || !identityDNSLabel.MatchString(p) {
			return false
		}
	}
	return true
}

// ValidIdentityScope checks the operator-selected Node and namespace before
// they can become API paths. The Node UID remains opaque.
func ValidIdentityScope(nodeName, nodeUID, namespace string) bool {
	return identityDNSName(nodeName) && validObservationID(nodeUID) &&
		len(namespace) <= 63 && identityDNSLabel.MatchString(namespace)
}

type identityMetadata struct {
	Name              string  `json:"name"`
	Namespace         string  `json:"namespace"`
	UID               string  `json:"uid"`
	ResourceVersion   string  `json:"resourceVersion"`
	Continue          string  `json:"continue"`
	DeletionTimestamp *string `json:"deletionTimestamp"`
}
type identityNode struct {
	APIVersion string           `json:"apiVersion"`
	Kind       string           `json:"kind"`
	Metadata   identityMetadata `json:"metadata"`
}
type identityPod struct {
	Metadata identityMetadata `json:"metadata"`
	Spec     struct {
		NodeName string `json:"nodeName"`
	} `json:"spec"`
}
type identityPodPage struct {
	APIVersion string           `json:"apiVersion"`
	Kind       string           `json:"kind"`
	Metadata   identityMetadata `json:"metadata"`
	Items      []identityPod    `json:"items"`
}

// CollectScopedIdentity brackets a normalized kubelet List with API reads of a
// pinned Node and the Pods in one operator-approved namespace on that Node.
// Foreign Pod owners are excluded from the returned scoped projection. An
// in-scope reference to a foreign Claim fails closed. No credential, host identity,
// historical allocation, health, or capacity authority is created here.
func CollectScopedIdentity(ctx context.Context, read IdentityJSONReader, reader PodResourcesReader, nodeName, expectedNodeUID, namespace string, maxWindow time.Duration) (CorrelatedObservation, error) {
	return collectScopedIdentity(ctx, read, reader, nodeName, expectedNodeUID, namespace, maxWindow, nil)
}

// beforeList is an optional synchronous observation inside the same bounded
// identity bracket. It must not retain the context or perform mutations.
func collectScopedIdentity(ctx context.Context, read IdentityJSONReader, reader PodResourcesReader, nodeName, expectedNodeUID, namespace string, maxWindow time.Duration, beforeList func(context.Context, time.Time) error) (CorrelatedObservation, error) {
	if ctx == nil || read == nil || reader == nil || !ValidIdentityScope(nodeName, expectedNodeUID, namespace) || maxWindow <= 0 || maxWindow > 30*time.Second {
		return CorrelatedObservation{}, errors.New("invalid scoped identity collection configuration")
	}
	ctx, cancel := context.WithTimeout(ctx, maxWindow)
	defer cancel()
	before, err := readIdentityFrame(ctx, read, nodeName, expectedNodeUID, namespace)
	if err != nil {
		return CorrelatedObservation{}, MarkFailure(FailureIdentityBefore, fmt.Errorf("before identity read: %w", err))
	}
	if beforeList != nil {
		if err := beforeList(ctx, before.ReadFinished); err != nil {
			return CorrelatedObservation{}, err
		}
	}
	snapshot, err := CollectPodResources(ctx, reader)
	if err != nil {
		return CorrelatedObservation{}, MarkFailure(FailurePodResources, err)
	}
	after, err := readIdentityFrame(ctx, read, nodeName, expectedNodeUID, namespace)
	if err != nil {
		return CorrelatedObservation{}, MarkFailure(FailureIdentityAfter, fmt.Errorf("after identity read: %w", err))
	}
	// The kubelet List is node-wide even when the API read is namespace-scoped.
	// Keep the complete normalized observation private. Never return foreign
	// identifiers or count omitted assignments as free resources.
	snapshot.PluginAssignments = slices.DeleteFunc(snapshot.PluginAssignments, func(a PluginAssignment) bool { return a.Namespace != namespace })
	snapshot.ClaimReferences = slices.DeleteFunc(snapshot.ClaimReferences, func(a ClaimAssignment) bool { return a.Namespace != namespace })
	for _, claim := range snapshot.ClaimReferences {
		if claim.ClaimNamespace != namespace {
			return CorrelatedObservation{}, MarkFailure(FailureConflict, errors.New("in-scope Pod references an out-of-scope claim"))
		}
	}
	pods, err := CorrelatePodResources(snapshot, before, after, expectedNodeUID, maxWindow)
	if err != nil {
		return CorrelatedObservation{}, MarkFailure(FailureConflict, err)
	}
	if err := ctx.Err(); err != nil {
		return CorrelatedObservation{}, err
	}
	return CorrelatedObservation{Namespace: namespace, NodeUID: expectedNodeUID, NodeResourceVersion: after.NodeResourceVersion, Snapshot: snapshot, Pods: pods}, nil
}

func readIdentityFrame(ctx context.Context, read IdentityJSONReader, nodeName, nodeUID, namespace string) (IdentityFrame, error) {
	invalid := errors.New("invalid or incomplete scoped Kubernetes identity response")
	if err := ctx.Err(); err != nil {
		return IdentityFrame{}, err
	}
	f := IdentityFrame{ReadStarted: time.Now().UTC()}
	m, err := readPinnedNodeIdentity(ctx, read, nodeName, nodeUID)
	if err != nil {
		return IdentityFrame{}, err
	}
	f.NodeName, f.NodeUID, f.NodeResourceVersion = m.Name, m.UID, m.ResourceVersion
	revision, continuation := "", ""
	seenTokens := map[string]bool{}
	seenNames := map[string]bool{}
	seenUIDs := map[string]bool{}
	for page := 0; page < 10; page++ {
		if err := ctx.Err(); err != nil {
			return IdentityFrame{}, err
		}
		params := url.Values{"fieldSelector": {"spec.nodeName=" + nodeName}, "limit": {"100"}}
		if continuation != "" {
			params.Set("continue", continuation)
		}
		var p identityPodPage
		if err := read(ctx, "/api/v1/namespaces/"+namespace+"/pods?"+params.Encode(), &p); err != nil {
			return IdentityFrame{}, err
		}
		if p.APIVersion != "v1" || p.Kind != "PodList" || !validObservationID(p.Metadata.ResourceVersion) || p.Items == nil || len(p.Items) > 100 || len(f.Pods)+len(p.Items) > 1000 {
			return IdentityFrame{}, invalid
		}
		if revision == "" {
			revision = p.Metadata.ResourceVersion
		} else if revision != p.Metadata.ResourceVersion {
			return IdentityFrame{}, invalid
		}
		for _, item := range p.Items {
			m := item.Metadata
			if m.Namespace != namespace || !identityDNSName(m.Name) || !validObservationID(m.UID) || !validObservationID(m.ResourceVersion) || item.Spec.NodeName != nodeName || seenNames[m.Name] || seenUIDs[m.UID] {
				return IdentityFrame{}, invalid
			}
			seenNames[m.Name] = true
			seenUIDs[m.UID] = true
			f.Pods = append(f.Pods, PodIdentity{Namespace: m.Namespace, Name: m.Name, UID: m.UID, ResourceVersion: m.ResourceVersion, NodeName: nodeName, Deleting: m.DeletionTimestamp != nil})
		}
		continuation = p.Metadata.Continue
		if continuation == "" {
			if err := ctx.Err(); err != nil {
				return IdentityFrame{}, err
			}
			f.ReadFinished = time.Now().UTC()
			return f, nil
		}
		if len(continuation) > 8192 || seenTokens[continuation] {
			return IdentityFrame{}, invalid
		}
		seenTokens[continuation] = true
	}
	return IdentityFrame{}, invalid
}

// readPinnedNodeIdentity shares the exact GET-only Node validation used by
// both scoped PodResources and native observation. The configured reader
// must establish API origin and credential trust.
func readPinnedNodeIdentity(ctx context.Context, read IdentityJSONReader, nodeName, nodeUID string) (identityMetadata, error) {
	if ctx == nil || read == nil || !identityDNSName(nodeName) || !validObservationID(nodeUID) {
		return identityMetadata{}, errors.New("invalid pinned Node configuration")
	}
	if err := ctx.Err(); err != nil {
		return identityMetadata{}, err
	}
	var n identityNode
	if err := read(ctx, "/api/v1/nodes/"+nodeName, &n); err != nil {
		return identityMetadata{}, err
	}
	m := n.Metadata
	if n.APIVersion != "v1" || n.Kind != "Node" || m.Namespace != "" || m.Name != nodeName || m.UID != nodeUID || !validObservationID(m.ResourceVersion) || m.DeletionTimestamp != nil {
		return identityMetadata{}, errors.New("invalid or changed pinned Kubernetes Node")
	}
	if err := ctx.Err(); err != nil {
		return identityMetadata{}, err
	}
	return m, nil
}

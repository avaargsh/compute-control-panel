package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// KueueQueueRoutePin is an independently provisioned expected route, not
// caller authority. ClusterNamespaceUID pins the kube-system Namespace
// identity at the configured endpoint; it is not a global cluster identity
// attestation. The tenant/project/pool QuotaBinding must be resolved by an
// independent trusted source before any future execution-path use.
type KueueQueueRoutePin struct {
	ClusterNamespaceUID string
	Namespace           string
	NamespaceUID        string
	LocalQueueName      string
	LocalQueueUID       string
	ClusterQueueName    string
	ClusterQueueUID     string
	FlavorName          string
	FlavorUID           string
}

// KueueQueueRouteObservation records read-only structural facts without an
// existing Job. It is NOT Provider READY, RBAC write permission, Kueue
// admission, a quota estimate, physical GPU evidence or a dispatch permit.
// The time interval is local observation time, not a signed receipt.
type KueueQueueRouteObservation struct {
	APIVersion                                                         string
	ClusterAnchor, Namespace, LocalQueue, ClusterQueue, ResourceFlavor KubernetesResourceRef
	ReadStartedAt, ReadCompletedAt                                     time.Time
	// Canonical node-label placement or "unsupported" for a Flavor shape
	// the bounded native class cannot execute. Empty means no node labels.
	FlavorPlacement string
}

type kueueRouteNamespace struct {
	APIVersion string   `json:"apiVersion"`
	Kind       string   `json:"kind"`
	Metadata   kubeMeta `json:"metadata"`
	Status     struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

func (p KueueQueueRoutePin) valid() bool {
	if !validKubeName(p.Namespace) || p.Namespace == "kube-system" ||
		!validKubeName(p.LocalQueueName) || !validKubeName(p.ClusterQueueName) || !validKubeName(p.FlavorName) {
		return false
	}
	for _, uid := range []string{p.ClusterNamespaceUID, p.NamespaceUID, p.LocalQueueUID, p.ClusterQueueUID, p.FlavorUID} {
		if len(uid) > 256 || !validPinnedQueueUID(uid) {
			return false
		}
	}
	return p.ClusterNamespaceUID != p.NamespaceUID
}

// ObserveQueueRouteCandidate is the v1beta1 read-only pre-Job path. It
// reuses the existing ServiceAccount reader and does not mount execution.
func (r *KubernetesObservationReader) ObserveQueueRouteCandidate(ctx context.Context, pin KueueQueueRoutePin) (KueueQueueRouteObservation, error) {
	if r == nil || r.kueueAPIVersion != KueueAPIV1Beta1 {
		return KueueQueueRouteObservation{}, ErrInvalidKueueObservation
	}
	return r.observeQueueRoute(ctx, pin)
}

func (r *KubernetesObservationReader) observeQueueRoute(ctx context.Context, pin KueueQueueRoutePin) (KueueQueueRouteObservation, error) {
	reject := func() (KueueQueueRouteObservation, error) {
		return KueueQueueRouteObservation{}, ErrInvalidKueueObservation
	}
	if r == nil || ctx == nil || !pin.valid() ||
		(r.kueueAPIVersion != KueueAPIV1Beta1 && r.kueueAPIVersion != KueueAPIV1Beta2) {
		return reject()
	}
	// A whole proof is bounded, not ten independent fifteen-second
	// requests. A caller deadline may shorten it further.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	started := time.Now().UTC()
	apiVersion := "kueue.x-k8s.io/" + r.kueueAPIVersion
	readNamespace := func(name, uid string) (KubernetesResourceRef, error) {
		var obj kueueRouteNamespace
		if err := r.read(ctx, "/api/v1/namespaces/"+name, &obj); err != nil {
			return KubernetesResourceRef{}, ErrInvalidKueueObservation
		}
		ref := refFromKube(obj.Metadata)
		if obj.APIVersion != "v1" || obj.Kind != "Namespace" || obj.Metadata.DeletionTimestamp != "" ||
			obj.Status.Phase != "Active" || ref.Namespace != "" || ref.Name != name || ref.UID != uid ||
			!validPinnedQueueUID(ref.ResourceVersion) {
			return KubernetesResourceRef{}, ErrInvalidKueueObservation
		}
		return ref, nil
	}
	sweep := func() (KueueQueueRouteObservation, error) {
		anchor, err := readNamespace("kube-system", pin.ClusterNamespaceUID)
		if err != nil {
			return reject()
		}
		ns, err := readNamespace(pin.Namespace, pin.NamespaceUID)
		if err != nil {
			return reject()
		}
		var local, cluster kueueQueueObject
		var flavor struct {
			APIVersion string          `json:"apiVersion"`
			Kind       string          `json:"kind"`
			Metadata   kubeMeta        `json:"metadata"`
			Spec       json.RawMessage `json:"spec"`
		}
		localPath := fmt.Sprintf("/apis/%s/namespaces/%s/localqueues/%s", apiVersion, pin.Namespace, pin.LocalQueueName)
		clusterPath := fmt.Sprintf("/apis/%s/clusterqueues/%s", apiVersion, pin.ClusterQueueName)
		if r.read(ctx, localPath, &local) != nil || r.read(ctx, clusterPath, &cluster) != nil ||
			local.APIVersion != apiVersion || local.Kind != "LocalQueue" ||
			cluster.APIVersion != apiVersion || cluster.Kind != "ClusterQueue" ||
			local.Metadata.DeletionTimestamp != "" || cluster.Metadata.DeletionTimestamp != "" {
			return reject()
		}
		lq, cq, err := validateKueueQueuePair(pin.Namespace, pin.LocalQueueName, pin.LocalQueueUID, pin.ClusterQueueName, pin.ClusterQueueUID, local, cluster)
		if err != nil {
			return reject()
		}
		// The current policy authorizes exactly one ResourceFlavor. A queue
		// offering alternative flavors is not a safe match to that policy.
		// Kueue, not CCP, decides resource coverage, admission and quotas.
		groups := cluster.Spec.ResourceGroups
		if len(groups) != 1 || len(groups[0].CoveredResources) == 0 ||
			len(groups[0].Flavors) != 1 || groups[0].Flavors[0].Name != pin.FlavorName {
			return reject()
		}
		flavorPath := fmt.Sprintf("/apis/%s/resourceflavors/%s", apiVersion, pin.FlavorName)
		if r.read(ctx, flavorPath, &flavor) != nil || flavor.APIVersion != apiVersion ||
			flavor.Kind != "ResourceFlavor" || flavor.Metadata.DeletionTimestamp != "" {
			return reject()
		}
		fr := refFromKube(flavor.Metadata)
		if fr.Namespace != "" || fr.Name != pin.FlavorName || fr.UID != pin.FlavorUID ||
			!validPinnedQueueUID(fr.ResourceVersion) {
			return reject()
		}
		return KueueQueueRouteObservation{APIVersion: apiVersion, ClusterAnchor: anchor, Namespace: ns, LocalQueue: lq, ClusterQueue: cq, ResourceFlavor: fr, FlavorPlacement: boundedFlavorPlacement(flavor.Spec)}, nil
	}
	first, err := sweep()
	if err != nil {
		return reject()
	}
	second, err := sweep()
	// ResourceVersion strings are opaque, compared only on the same object.
	// Two matching sweeps do not establish a transactional API snapshot.
	if err != nil || first != second || ctx.Err() != nil {
		return reject()
	}
	first.ReadStartedAt, first.ReadCompletedAt = started, time.Now().UTC()
	return first, nil
}

// The bounded v0.1 class supports the ordinary label-selected resource
// flavor (at most eight labels). Taints, injected tolerations, TAS and
// unknown future placement fields are not silently treated as label-only.
var kueueLabelPart = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9_.-]{0,61}[A-Za-z0-9])?$`)

func flavorPlacementLabels(labels map[string]string) (string, bool) {
	if len(labels) == 0 {
		return "", true
	}
	if len(labels) > 8 {
		return "", false
	}
	for k, v := range labels {
		prefix, name, qualified := strings.Cut(k, "/")
		if !qualified {
			name = prefix
		} else if !validResourceSliceName(prefix) {
			return "", false
		}
		if !kueueLabelPart.MatchString(name) || (v != "" && !kueueLabelPart.MatchString(v)) {
			return "", false
		}
	}
	b, err := json.Marshal(labels)
	return string(b), err == nil
}

func boundedFlavorPlacement(raw json.RawMessage) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return "unsupported"
	}
	var labels map[string]string
	for k, v := range fields {
		switch k {
		case "nodeLabels":
			if json.Unmarshal(v, &labels) != nil || labels == nil {
				return "unsupported"
			}
		case "nodeTaints", "tolerations":
			var a []json.RawMessage
			if json.Unmarshal(v, &a) != nil || a == nil || len(a) != 0 {
				return "unsupported"
			}
		default:
			return "unsupported"
		}
	}
	placement, ok := flavorPlacementLabels(labels)
	if !ok {
		return "unsupported"
	}
	return placement
}

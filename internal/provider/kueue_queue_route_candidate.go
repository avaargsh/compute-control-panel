package provider

import (
	"context"
	"fmt"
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
		var local, cluster, flavor kueueQueueObject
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
		return KueueQueueRouteObservation{APIVersion: apiVersion, ClusterAnchor: anchor, Namespace: ns, LocalQueue: lq, ClusterQueue: cq, ResourceFlavor: fr}, nil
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

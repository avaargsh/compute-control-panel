package gpuobservation

import (
	"errors"
	"slices"
	"strings"
	"time"
)

// PodIdentity is a read-only identity observation from a Kubernetes API reader.
// ResourceVersion is opaque and is only compared for equality.
type PodIdentity struct {
	Namespace, Name, UID, ResourceVersion, NodeName string
	Deleting                                        bool
}

// IdentityFrame brackets a PodResources collection with independently obtained
// API observations. The caller must establish the API source, node identity,
// and clock integrity; this structure is not an authenticated receipt.
type IdentityFrame struct {
	ReadStarted, ReadFinished              time.Time
	NodeName, NodeUID, NodeResourceVersion string
	Pods                                   []PodIdentity
}

// CorrelatePodResources returns only candidate Pod identities for positive
// allocation references whose name, UID, revision and node binding agree on
// both sides of the collection. It does not prove historical kubelet identity,
// claim UID, device health, FREE, release, or capacity. Callers must separately
// establish source trust and freshness before using any candidate as evidence.
func CorrelatePodResources(snapshot PodResourceSnapshot, before, after IdentityFrame, expectedNodeUID string, maxWindow time.Duration) ([]PodIdentity, error) {
	fail := func() ([]PodIdentity, error) { return nil, errors.New("unproven PodResources identity correlation") }
	if maxWindow <= 0 || !validObservationID(expectedNodeUID) || before.NodeUID != expectedNodeUID || after.NodeUID != expectedNodeUID ||
		!validObservationID(before.NodeName) || before.NodeName != after.NodeName ||
		!validObservationID(before.NodeResourceVersion) || before.NodeResourceVersion != after.NodeResourceVersion ||
		before.ReadStarted.IsZero() || before.ReadFinished.IsZero() || snapshot.StartedAt.IsZero() || snapshot.FinishedAt.IsZero() || after.ReadStarted.IsZero() || after.ReadFinished.IsZero() ||
		before.ReadFinished.Before(before.ReadStarted) || snapshot.StartedAt.Before(before.ReadFinished) || snapshot.FinishedAt.Before(snapshot.StartedAt) || after.ReadStarted.Before(snapshot.FinishedAt) || after.ReadFinished.Before(after.ReadStarted) || after.ReadFinished.Sub(before.ReadStarted) > maxWindow ||
		len(snapshot.PluginAssignments) > maxPodResourceRecords || len(snapshot.ClaimReferences) > maxPodResourceRecords-len(snapshot.PluginAssignments) {
		return fail()
	}
	index := func(frame IdentityFrame) (map[[2]string]PodIdentity, bool) {
		if len(frame.Pods) > maxPodResourceRecords {
			return nil, false
		}
		out := make(map[[2]string]PodIdentity, len(frame.Pods))
		for _, p := range frame.Pods {
			key := [2]string{p.Namespace, p.Name}
			if _, exists := out[key]; exists {
				return nil, false
			}
			if !validObservationID(p.Namespace) || !validObservationID(p.Name) || !validObservationID(p.UID) || !validObservationID(p.ResourceVersion) || p.NodeName != frame.NodeName {
				return nil, false
			}
			out[key] = p
		}
		return out, true
	}
	b, ok := index(before)
	if !ok {
		return fail()
	}
	a, ok := index(after)
	if !ok {
		return fail()
	}
	matches := make(map[[2]string]PodIdentity)
	add := func(ns, name string) bool {
		key := [2]string{ns, name}
		old, ok := b[key]
		if !ok || old.Deleting {
			return false
		}
		current, ok := a[key]
		if !ok || current != old {
			return false
		}
		matches[key] = old
		return true
	}
	for _, x := range snapshot.PluginAssignments {
		if !add(x.Namespace, x.Pod) {
			return fail()
		}
	}
	for _, x := range snapshot.ClaimReferences {
		if !add(x.Namespace, x.Pod) {
			return fail()
		}
	}
	out := make([]PodIdentity, 0, len(matches))
	for _, p := range matches {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b PodIdentity) int {
		if n := strings.Compare(a.Namespace, b.Namespace); n != 0 {
			return n
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

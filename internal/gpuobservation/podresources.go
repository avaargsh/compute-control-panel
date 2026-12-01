package gpuobservation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
)

const maxPodResourceRecords = 65536

// PodResourcesReader is the boundary for a trusted node-local v1 List client.
// The transport must honor context deadlines, bound decoded message size and
// propagate RPC failure; it must not silently omit unsupported allocation data.
type PodResourcesReader interface {
	List(context.Context) (*PodResourcesResponse, error)
}

// PodResourcesResponse is a narrow projection of a successful List response,
// not the protobuf wire schema. It preserves plugin IDs and DRA claim references
// separately. Claim references do not establish individual DRA devices.
type PodResourcesResponse struct {
	Pods []PodResources
}

type PodResources struct {
	Namespace, Name string
	Containers      []ContainerResources
}

type ContainerResources struct {
	Name    string
	Devices []PluginDeviceGroup
	Claims  []ClaimReference
}

type PluginDeviceGroup struct {
	ResourceName string
	DeviceIDs    []string
}

type ClaimReference struct {
	Namespace, Name string
}

type PluginAssignment struct {
	Namespace, Pod, Container, ResourceName, DeviceID string
}

type ClaimAssignment struct {
	Namespace, Pod, Container, ClaimNamespace, ClaimName string
}

// PodResourceSnapshot contains positive assignment observations only.
// Empty results do not prove FREE. Names do not establish Pod or Node UID.
// Multiple owners of the same opaque ID are preserved, not counted as GPUs.
type PodResourceSnapshot struct {
	StartedAt, FinishedAt time.Time
	PluginAssignments     []PluginAssignment
	ClaimReferences       []ClaimAssignment
}

func CollectPodResources(ctx context.Context, reader PodResourcesReader) (PodResourceSnapshot, error) {
	if reader == nil {
		return PodResourceSnapshot{}, errors.New("missing PodResources reader")
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return PodResourceSnapshot{}, err
	}
	start := time.Now().UTC()
	response, err := reader.List(ctx)
	if err != nil {
		return PodResourceSnapshot{}, fmt.Errorf("PodResources List failed: %w", err)
	}
	finish := time.Now().UTC()
	if err := ctx.Err(); err != nil {
		return PodResourceSnapshot{}, err
	}
	if finish.Before(start) {
		return PodResourceSnapshot{}, errors.New("PodResources clock reversed")
	}
	out, err := NormalizePodResources(response)
	if err != nil {
		return PodResourceSnapshot{}, err
	}
	if err := ctx.Err(); err != nil {
		return PodResourceSnapshot{}, err
	}
	out.StartedAt, out.FinishedAt = start, finish
	return out, nil
}

func validObservationID(s string) bool {
	return len(s) > 0 && len(s) <= 253 && strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || r == unicode.ReplacementChar
	}) == -1
}

// NormalizePodResources copies bounded, syntactically valid observations.
// It never maps a plugin ID to a physical UUID or treats an absent assignment
// as release. A separate transport must handle Pod-level and DRA device data.
func NormalizePodResources(response *PodResourcesResponse) (PodResourceSnapshot, error) {
	fail := func() (PodResourceSnapshot, error) {
		return PodResourceSnapshot{}, errors.New("invalid or oversized PodResources observation")
	}
	if response == nil {
		return fail()
	}
	remaining := maxPodResourceRecords
	take := func(n int) bool {
		if n > remaining {
			return false
		}
		remaining -= n
		return true
	}
	if !take(len(response.Pods)) {
		return fail()
	}
	var out PodResourceSnapshot
	pods := make(map[[2]string]bool)
	plugins := make(map[PluginAssignment]bool)
	claims := make(map[ClaimAssignment]bool)
	for _, p := range response.Pods {
		pk := [2]string{p.Namespace, p.Name}
		if !validObservationID(p.Namespace) || !validObservationID(p.Name) || pods[pk] || !take(len(p.Containers)) {
			return fail()
		}
		pods[pk] = true
		containers := make(map[string]bool)
		for _, c := range p.Containers {
			if !validObservationID(c.Name) || containers[c.Name] || !take(len(c.Devices)) || !take(len(c.Claims)) {
				return fail()
			}
			containers[c.Name] = true
			for _, group := range c.Devices {
				if !validObservationID(group.ResourceName) || len(group.DeviceIDs) == 0 || !take(len(group.DeviceIDs)) {
					return fail()
				}
				for _, id := range group.DeviceIDs {
					a := PluginAssignment{Namespace: p.Namespace, Pod: p.Name, Container: c.Name, ResourceName: group.ResourceName, DeviceID: id}
					if !validObservationID(id) || plugins[a] {
						return fail()
					}
					plugins[a] = true
					out.PluginAssignments = append(out.PluginAssignments, a)
				}
			}
			for _, claim := range c.Claims {
				if !validObservationID(claim.Namespace) || !validObservationID(claim.Name) {
					return fail()
				}
				a := ClaimAssignment{Namespace: p.Namespace, Pod: p.Name, Container: c.Name, ClaimNamespace: claim.Namespace, ClaimName: claim.Name}
				if !claims[a] {
					claims[a] = true
					out.ClaimReferences = append(out.ClaimReferences, a)
				}
			}
		}
	}
	slices.SortFunc(out.PluginAssignments, func(a, b PluginAssignment) int {
		return slices.Compare([]string{a.Namespace, a.Pod, a.Container, a.ResourceName, a.DeviceID},
			[]string{b.Namespace, b.Pod, b.Container, b.ResourceName, b.DeviceID})
	})
	slices.SortFunc(out.ClaimReferences, func(a, b ClaimAssignment) int {
		return slices.Compare([]string{a.Namespace, a.Pod, a.Container, a.ClaimNamespace, a.ClaimName},
			[]string{b.Namespace, b.Pod, b.Container, b.ClaimNamespace, b.ClaimName})
	})
	return out, nil
}

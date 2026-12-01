package gpuobservation

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestNormalizePodResourcesPreservesOpaqueAssignments(t *testing.T) {
	input := &PodResourcesResponse{Pods: []PodResources{
		{Namespace: "ns", Name: "pod-b", Containers: []ContainerResources{
			{Name: "worker", Devices: []PluginDeviceGroup{{ResourceName: "nvidia.com/gpu", DeviceIDs: []string{"opaque-2", "opaque-1"}}}},
		}},
		{Namespace: "ns", Name: "pod-a", Containers: []ContainerResources{
			{Name: "worker", Devices: []PluginDeviceGroup{{ResourceName: "nvidia.com/gpu", DeviceIDs: []string{"opaque-1"}}},
				Claims: []ClaimReference{{Namespace: "ns", Name: "claim-a"}}},
		}},
	}}
	got, err := NormalizePodResources(input)
	want := []PluginAssignment{
		{Namespace: "ns", Pod: "pod-a", Container: "worker", ResourceName: "nvidia.com/gpu", DeviceID: "opaque-1"},
		{Namespace: "ns", Pod: "pod-b", Container: "worker", ResourceName: "nvidia.com/gpu", DeviceID: "opaque-1"},
		{Namespace: "ns", Pod: "pod-b", Container: "worker", ResourceName: "nvidia.com/gpu", DeviceID: "opaque-2"},
	}
	if err != nil || !reflect.DeepEqual(got.PluginAssignments, want) || len(got.ClaimReferences) != 1 ||
		got.ClaimReferences[0] != (ClaimAssignment{Namespace: "ns", Pod: "pod-a", Container: "worker", ClaimNamespace: "ns", ClaimName: "claim-a"}) {
		t.Fatalf("observations=%+v error=%v", got, err)
	}
	input.Pods[1].Containers[0].Devices[0].DeviceIDs[0] = "mutated"
	if !reflect.DeepEqual(got.PluginAssignments, want) {
		t.Fatal("snapshot aliases source memory")
	}
}

func TestNormalizePodResourcesRejectsMalformedSnapshot(t *testing.T) {
	valid := func() *PodResourcesResponse {
		return &PodResourcesResponse{Pods: []PodResources{{Namespace: "ns", Name: "pod", Containers: []ContainerResources{
			{Name: "worker", Devices: []PluginDeviceGroup{{ResourceName: "nvidia.com/gpu", DeviceIDs: []string{"opaque"}}}},
		}}}}
	}
	for name, mutate := range map[string]func(*PodResourcesResponse){
		"missing namespace":       func(r *PodResourcesResponse) { r.Pods[0].Namespace = "" },
		"duplicate pod":           func(r *PodResourcesResponse) { r.Pods = append(r.Pods, r.Pods[0]) },
		"duplicate container":     func(r *PodResourcesResponse) { r.Pods[0].Containers = append(r.Pods[0].Containers, r.Pods[0].Containers[0]) },
		"duplicate device":        func(r *PodResourcesResponse) { r.Pods[0].Containers[0].Devices[0].DeviceIDs = []string{"opaque", "opaque"} },
		"blank device":            func(r *PodResourcesResponse) { r.Pods[0].Containers[0].Devices[0].DeviceIDs = []string{""} },
		"missing resource":        func(r *PodResourcesResponse) { r.Pods[0].Containers[0].Devices[0].ResourceName = "" },
		"missing claim namespace": func(r *PodResourcesResponse) { r.Pods[0].Containers[0].Claims = []ClaimReference{{Name: "claim"}} },
		"too many pods":           func(r *PodResourcesResponse) { r.Pods = make([]PodResources, maxPodResourceRecords+1) },
	} {
		t.Run(name, func(t *testing.T) {
			r := valid()
			mutate(r)
			got, err := NormalizePodResources(r)
			if err == nil || len(got.PluginAssignments) != 0 || len(got.ClaimReferences) != 0 {
				t.Fatalf("accepted partial data: %+v %v", got, err)
			}
		})
	}
	if _, err := NormalizePodResources(nil); err == nil {
		t.Fatal("accepted missing response")
	}
	if got, err := NormalizePodResources(&PodResourcesResponse{}); err != nil || len(got.PluginAssignments) != 0 {
		t.Fatalf("empty response is valid observation, not free capacity: %+v %v", got, err)
	}
}

type podResourcesReaderFunc func(context.Context) (*PodResourcesResponse, error)

func (f podResourcesReaderFunc) List(ctx context.Context) (*PodResourcesResponse, error) {
	return f(ctx)
}

func TestCollectPodResources(t *testing.T) {
	reader := podResourcesReaderFunc(func(ctx context.Context) (*PodResourcesResponse, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("missing collection deadline")
		}
		return &PodResourcesResponse{}, nil
	})
	got, err := CollectPodResources(context.Background(), reader)
	if err != nil || got.StartedAt.IsZero() || got.FinishedAt.Before(got.StartedAt) {
		t.Fatalf("snapshot=%+v err=%v", got, err)
	}
	for _, fail := range []PodResourcesReader{
		nil,
		podResourcesReaderFunc(func(context.Context) (*PodResourcesResponse, error) { return nil, nil }),
		podResourcesReaderFunc(func(context.Context) (*PodResourcesResponse, error) { return &PodResourcesResponse{}, errors.New("RPC error") }),
	} {
		got, err := CollectPodResources(context.Background(), fail)
		if err == nil || !got.StartedAt.IsZero() {
			t.Fatalf("failed read accepted: %+v %v", got, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := CollectPodResources(ctx, reader); err == nil {
		t.Fatal("canceled read accepted")
	}
}

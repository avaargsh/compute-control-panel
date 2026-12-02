package provider

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

func TestCollectScheduledPluginInputs(t *testing.T) {
	for _, name := range []string{"stable", "empty positive view", "before denied", "after denied", "kubelet failed", "claim RV drift", "node RV drift", "slice RV drift", "Pod replacement", "scoped UID drift", "scoped RV drift", "foreign namespace", "wrong node", "wrong Pod node", "cancelled", "invalid window", "outside window"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			device := DRAAllocatedDevice{Request: "gpu", Driver: "driver", Pool: "pool", Device: "device"}
			q := DRAMultiSliceQuery{ExpectedNodeUID: "node-uid", Devices: DRADeviceSetQuery{Pod: DRAPodClaimQuery{ExpectedNodeName: "node", Claim: DRAClaimQuery{Namespace: "ns", PodName: "p", ExpectedPodUID: "pod-uid", ClaimName: "c", ExpectedClaimUID: "claim-uid"}}, Devices: []DRAAllocatedDevice{device}}}
			read := func() DRAMultiSliceObservation {
				return DRAMultiSliceObservation{NodeUID: "node-uid", NodeResourceVersion: "10", PoolGeneration: 1, PoolResourceSliceCount: 1, PodClaim: DRADeviceSetObservation{Pod: KubernetesResourceRef{Namespace: "ns", Name: "p", UID: "pod-uid", ResourceVersion: "21"}, Claim: KubernetesResourceRef{Namespace: "ns", Name: "c", UID: "claim-uid", ResourceVersion: "31"}, NodeName: "node", Devices: []DRAAllocatedDevice{device}}, Devices: []DRAMultiSliceDevice{{DRAAllocatedDevice: device, NodeUID: "node-uid", SliceUID: "slice-uid", SliceResourceVersion: "41"}}}
			}
			calls := 0
			dra := func(context.Context) (DRAMultiSliceObservation, error) {
				calls++
				x := read()
				if (name == "before denied" && calls == 1) || (name == "after denied" && calls == 2) {
					return DRAMultiSliceObservation{}, errors.New("denied")
				}
				if calls == 2 {
					switch name {
					case "claim RV drift":
						x.PodClaim.Claim.ResourceVersion = "32"
					case "node RV drift":
						x.NodeResourceVersion = "11"
					case "slice RV drift":
						x.Devices[0].SliceResourceVersion = "42"
					case "Pod replacement":
						x.PodClaim.Pod.UID = "successor"
					case "cancelled":
						cancel()
					}
				}
				return x, nil
			}
			kubelet := func(context.Context) (gpuobservation.CorrelatedObservation, error) {
				if calls != 1 {
					t.Fatal("must read DRA before kubelet")
				}
				if name == "kubelet failed" {
					return gpuobservation.CorrelatedObservation{}, errors.New("unavailable")
				}
				now := time.Now().UTC()
				x := gpuobservation.CorrelatedObservation{Namespace: "ns", NodeUID: "node-uid", Snapshot: gpuobservation.PodResourceSnapshot{StartedAt: now, FinishedAt: now}, Pods: []gpuobservation.PodIdentity{{Namespace: "ns", Name: "p", UID: "pod-uid", ResourceVersion: "21", NodeName: "node"}}}
				switch name {
				case "empty positive view":
					x.Pods = nil
				case "scoped UID drift":
					x.Pods[0].UID = "successor"
				case "scoped RV drift":
					x.Pods[0].ResourceVersion = "22"
				case "foreign namespace":
					x.Namespace = "foreign"
				case "wrong node":
					x.NodeUID = "foreign"
				case "wrong Pod node":
					x.Pods[0].NodeName = "foreign"
				case "outside window":
					x.Snapshot.StartedAt = now.Add(-time.Minute)
				}
				return x, nil
			}
			window := time.Second
			if name == "invalid window" {
				window = time.Minute
			}
			got, err := collectScheduledPluginInputs(ctx, q, window, dra, kubelet)
			if name != "stable" && name != "empty positive view" {
				if err == nil || !reflect.DeepEqual(got, ScheduledPluginInputs{}) {
					t.Fatalf("accepted inconsistent inputs %+v err=%v", got, err)
				}
				return
			}
			want := pd.ScheduledDevice{Driver: "driver", Pool: "pool", Device: "device", ClaimUID: "claim-uid", ClaimResourceVersion: "31", PodUID: "pod-uid", PodResourceVersion: "21", NodeUID: "node-uid", SliceUID: "slice-uid", SliceResourceVersion: "41"}
			if err != nil || calls != 2 || !reflect.DeepEqual(got.Scheduled, []pd.ScheduledDevice{want}) || got.ScheduledObservedAt.IsZero() || got.ScheduledObservedAt.After(got.Observed.Snapshot.StartedAt) {
				t.Fatalf("got=%+v err=%v", got, err)
			}
		})
	}
}

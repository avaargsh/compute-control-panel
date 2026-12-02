package gpuobservation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCollectScopedNodeGPUObservation(t *testing.T) {
	const uuid = "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"
	for _, tc := range []string{"stable", "native mismatch", "native utilization invalid", "node revision drift", "pod replaced", "List failure", "foreign claim", "missing UUIDs", "duplicate UUIDs", "invalid UUID", "relative probe", "same collectors", "missing probe", "directory probe", "nonexecutable SMI", "symlink alias", "hardlink alias", "distinct symlink"} {
		t.Run(tc, func(t *testing.T) {
			dir := t.TempDir()
			probe, smi := filepath.Join(dir, "nvml"), filepath.Join(dir, "smi")
			activity := "67,23"
			if tc == "native utilization invalid" {
				activity = "101,23"
			}
			if err := os.WriteFile(probe, []byte("#!/bin/sh\nprintf '"+uuid+",8589934592,1048576,42,0,"+activity+"\\n'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			total := "8192"
			if tc == "native mismatch" {
				total = "4096"
			}
			if err := os.WriteFile(smi, []byte("#!/bin/sh\nprintf '"+uuid+", "+total+", 17\\n'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			nodeReads, podReads, lists := 0, 0, 0
			read := func(_ context.Context, path string, out any) error {
				var body string
				switch {
				case path == "/api/v1/nodes/node":
					nodeReads++
					rv := "n/1"
					if tc == "node revision drift" && nodeReads == 2 {
						rv = "n/2"
					}
					body = fmt.Sprintf("{\"apiVersion\":\"v1\",\"kind\":\"Node\",\"metadata\":{\"name\":\"node\",\"uid\":\"node-uid\",\"resourceVersion\":%q}}", rv)
				case strings.HasPrefix(path, "/api/v1/namespaces/ns/pods?"):
					podReads++
					uid := "p-uid"
					if tc == "pod replaced" && podReads == 2 {
						uid = "new"
					}
					body = fmt.Sprintf("{\"apiVersion\":\"v1\",\"kind\":\"PodList\",\"metadata\":{\"resourceVersion\":\"l/1\"},\"items\":[{\"metadata\":{\"namespace\":\"ns\",\"name\":\"p\",\"uid\":%q,\"resourceVersion\":\"p/1\"},\"spec\":{\"nodeName\":\"node\"}}]}", uid)
				default:
					t.Fatalf("unexpected read %s", path)
				}
				return json.Unmarshal([]byte(body), out)
			}
			reader := listFunc(func(context.Context) (*PodResourcesResponse, error) {
				lists++
				if nodeReads != 1 || podReads != 1 {
					t.Fatal("List outside identity bracket")
				}
				if tc == "List failure" {
					return nil, errors.New("unavailable")
				}
				claimNS := "ns"
				if tc == "foreign claim" {
					claimNS = "foreign"
				}
				return &PodResourcesResponse{Pods: []PodResources{
					{Namespace: "ns", Name: "p", Containers: []ContainerResources{{
						Name: "worker", Devices: []PluginDeviceGroup{{ResourceName: "nvidia.com/gpu", DeviceIDs: []string{"opaque-device"}}},
						Claims: []ClaimReference{{Namespace: claimNS, Name: "claim"}},
					}}},
					{Namespace: "foreign", Name: "private", Containers: []ContainerResources{{
						Name: "worker", Devices: []PluginDeviceGroup{{ResourceName: "nvidia.com/gpu", DeviceIDs: []string{"private-device"}}},
					}}},
				}}, nil
			})
			cfg := ScopedNodeGPUConfig{
				NodeName: "node", NodeUID: "node-uid", Namespace: "ns",
				Probe: probe, SMI: smi, ExpectedUUIDs: []string{uuid},
			}
			invalidConfig := true
			switch tc {
			case "missing UUIDs":
				cfg.ExpectedUUIDs = nil
			case "duplicate UUIDs":
				cfg.ExpectedUUIDs = []string{uuid, uuid}
			case "invalid UUID":
				cfg.ExpectedUUIDs = []string{"not-a-uuid"}
			case "relative probe":
				cfg.Probe = "nvml"
			case "same collectors":
				cfg.SMI = cfg.Probe
			case "missing probe":
				cfg.Probe = filepath.Join(dir, "missing-probe")
			case "directory probe":
				cfg.Probe = dir
			case "nonexecutable SMI":
				if err := os.Chmod(smi, 0600); err != nil {
					t.Fatal(err)
				}
			case "symlink alias", "hardlink alias", "distinct symlink":
				cfg.SMI = filepath.Join(dir, "alias")
				var err error
				switch tc {
				case "symlink alias":
					err = os.Symlink(probe, cfg.SMI)
				case "hardlink alias":
					err = os.Link(probe, cfg.SMI)
				case "distinct symlink":
					err = os.Symlink(smi, cfg.SMI)
					invalidConfig = false
				}
				if err != nil {
					t.Fatal(err)
				}
			default:
				invalidConfig = false
			}
			got, err := CollectScopedNodeGPUObservation(context.Background(), read, reader, cfg)
			if tc != "stable" && tc != "distinct symlink" {
				if err == nil || got.NodeName != "" || len(got.Native.NVML.Devices) != 0 || got.References.NodeUID != "" {
					t.Fatalf("partial or invalid result: %+v %v", got, err)
				}
				want := map[string]FailureStage{
					"native mismatch": FailureMismatch, "native utilization invalid": FailureNVML, "node revision drift": FailureConflict,
					"pod replaced": FailureConflict, "List failure": FailurePodResources, "foreign claim": FailureConflict,
				}[tc]
				if invalidConfig {
					want = FailureLocalConfig
				}
				code, hint := PublicFailure(err)
				if want == "" || code != string(want) || hint == "" || strings.Contains(hint, uuid) {
					t.Fatalf("unexpected public failure code %q want %q", code, want)
				}
				if (tc == "native mismatch" || tc == "native utilization invalid") && (lists != 0 || nodeReads != 1 || podReads != 1) {
					t.Fatal("native failure reached kubelet or second identity fence")
				}
				if invalidConfig && (nodeReads != 0 || podReads != 0 || lists != 0) {
					t.Fatalf("invalid local configuration reached observation sources: nodes=%d pods=%d kubelet=%d", nodeReads, podReads, lists)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			refs := got.References
			if got.NodeName != "node" || refs.NodeUID != "node-uid" || refs.NodeResourceVersion != "n/1" || refs.Namespace != "ns" ||
				nodeReads != 2 || podReads != 2 || lists != 1 ||
				len(refs.Pods) != 1 || refs.Pods[0].UID != "p-uid" ||
				len(refs.Snapshot.PluginAssignments) != 1 || refs.Snapshot.PluginAssignments[0].DeviceID != "opaque-device" ||
				len(refs.Snapshot.ClaimReferences) != 1 || refs.Snapshot.ClaimReferences[0].ClaimName != "claim" ||
				len(got.Native.NVML.Devices) != 1 || got.Native.NVML.Devices[0].UUID != uuid ||
				refs.Snapshot.StartedAt.Before(got.Native.SMI.FinishedAt) {
				t.Fatal("scoped native/reference projection did not preserve distinct observations")
			}
			device := got.Native.NVML.Devices[0]
			if device.GPUUtilizationPercent == nil || *device.GPUUtilizationPercent != 67 ||
				device.MemoryActivityPercent == nil || *device.MemoryActivityPercent != 23 {
				t.Fatal("scoped collector lost utilization")
			}
		})
	}
}

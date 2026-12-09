package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

func TestWriteNodeNVIDIACapabilityReport(t *testing.T) {
	for _, name := range []string{"fresh", "expired", "canceled", "invalid_window", "missing_native", "missing_metadata", "metadata_before_native", "native_outside_node", "metadata_after_node", "native_expired", "metadata_expired", "foreign_source", "foreign_vendor", "replacement_uuid", "duplicate_uuid", "zero_memory", "missing_identity"} {
		t.Run(name, func(t *testing.T) {
			now := time.Now().UTC()
			start := now.Add(-time.Second)
			obs := gpuobservation.NodeNVIDIACapabilityObservation{NodeName: "node-a", NodeUID: "uid-a", NodeResourceVersion: "rv-a", StartedAt: start, FinishedAt: now, ExpiresAt: now.Add(4 * time.Second)}
			id := gpuobservation.ReportedGPUIdentity{Vendor: "nvidia", UUID: "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"}
			memory := uint64(1<<54 + 1)
			obs.NVML = gpuobservation.AcceleratorCapabilityObservation{Schema: gpuobservation.CapabilityObservationV0, Authority: "UNSIGNED_LOCAL", Vendor: "nvidia", Source: "nvml", StartedAt: start, FinishedAt: start.Add(100 * time.Millisecond), ExpiresAt: obs.ExpiresAt, Devices: []gpuobservation.DeviceCapability{{Identity: &id, TotalMemoryBytes: &memory}}}
			obs.Metadata = gpuobservation.AcceleratorCapabilityObservation{Schema: gpuobservation.CapabilityObservationV0, Authority: "UNSIGNED_LOCAL", Vendor: "nvidia", Source: "nvidia-smi/metadata", StartedAt: start.Add(200 * time.Millisecond), FinishedAt: now, ExpiresAt: obs.ExpiresAt, Devices: []gpuobservation.DeviceCapability{{Identity: &id, Model: "fixture", PCIBDF: "0000:af:00.0", DriverVersion: "550.54.15"}}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch name {
			case "expired":
				obs.ExpiresAt = now
			case "canceled":
				cancel()
			case "invalid_window":
				obs.FinishedAt = start.Add(-time.Second)
			case "missing_native":
				obs.NVML.Devices = nil
			case "missing_metadata":
				obs.Metadata.Devices = nil
			case "metadata_before_native":
				obs.Metadata.StartedAt = start
			case "native_outside_node":
				obs.NVML.StartedAt = start.Add(-time.Second)
			case "metadata_after_node":
				obs.Metadata.FinishedAt = now.Add(time.Second)
			case "native_expired":
				obs.NVML.ExpiresAt = now
			case "metadata_expired":
				obs.Metadata.ExpiresAt = now
			case "foreign_source":
				obs.Metadata.Source = "nvml"
			case "foreign_vendor":
				obs.Metadata.Vendor = "metax"
			case "replacement_uuid":
				obs.Metadata.Devices[0].Identity = &gpuobservation.ReportedGPUIdentity{Vendor: "nvidia", UUID: "GPU-cccccccc-0000-1111-2222-bbbbbbbbbbbb"}
			case "duplicate_uuid":
				obs.NVML.Devices = append(obs.NVML.Devices, obs.NVML.Devices[0])
				obs.Metadata.Devices = append(obs.Metadata.Devices, obs.Metadata.Devices[0])
			case "zero_memory":
				*obs.NVML.Devices[0].TotalMemoryBytes = 0
			case "missing_identity":
				obs.Metadata.Devices[0].Identity = nil
			}
			var out bytes.Buffer
			err := writeNodeNVIDIACapabilityReport(ctx, &out, "fixture-build", obs)
			if name != "fresh" {
				if err == nil || out.Len() != 0 || (name == "canceled" && !errors.Is(err, context.Canceled)) {
					t.Fatalf("invalid observation emitted: %q %v", out.String(), err)
				}
				return
			}
			var report struct {
				Schema            string                                         `json:"schema"`
				Build             string                                         `json:"build"`
				Observation       gpuobservation.NodeNVIDIACapabilityObservation `json:"node_capabilities"`
				APINodePinned     bool                                           `json:"api_node_pinned"`
				LocalHostAttested bool                                           `json:"local_host_attested"`
				Signed            bool                                           `json:"signed"`
				CapacityAuthority bool                                           `json:"capacity_authority"`
			}
			if err != nil || json.Unmarshal(out.Bytes(), &report) != nil || report.Schema != "ccp.node-nvidia-capabilities.v0" || report.Build != "fixture-build" || !report.APINodePinned || report.LocalHostAttested || report.Signed || report.CapacityAuthority || report.Observation.NodeUID != "uid-a" || len(report.Observation.NVML.Devices) != 1 || *report.Observation.NVML.Devices[0].TotalMemoryBytes != memory || report.Observation.Metadata.Devices[0].DriverVersion != "550.54.15" || !bytes.Contains(out.Bytes(), []byte(`"total_memory_bytes":"18014398509481985"`)) {
				t.Fatalf("bad report: %s %v", out.String(), err)
			}
		})
	}
}

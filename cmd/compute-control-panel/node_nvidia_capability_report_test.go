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
	for _, name := range []string{"fresh", "expired", "canceled", "invalid_window"} {
		t.Run(name, func(t *testing.T) {
			now := time.Now().UTC()
			start := now.Add(-time.Second)
			obs := gpuobservation.NodeNVIDIACapabilityObservation{NodeName: "node-a", NodeUID: "uid-a", NodeResourceVersion: "rv-a", StartedAt: start, FinishedAt: now, ExpiresAt: now.Add(4 * time.Second)}
			id := gpuobservation.ReportedGPUIdentity{Vendor: "nvidia", UUID: "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"}
			memory := uint64(1<<54 + 1)
			obs.NVML = gpuobservation.AcceleratorCapabilityObservation{Schema: gpuobservation.CapabilityObservationV0, Authority: "UNSIGNED_LOCAL", Vendor: "nvidia", Source: "nvml", StartedAt: start, FinishedAt: now, ExpiresAt: obs.ExpiresAt, Devices: []gpuobservation.DeviceCapability{{Identity: &id, TotalMemoryBytes: &memory}}}
			obs.Metadata = gpuobservation.AcceleratorCapabilityObservation{Schema: gpuobservation.CapabilityObservationV0, Authority: "UNSIGNED_LOCAL", Vendor: "nvidia", Source: "nvidia-smi/metadata", StartedAt: start, FinishedAt: now, ExpiresAt: obs.ExpiresAt, Devices: []gpuobservation.DeviceCapability{{Identity: &id, Model: "fixture", PCIBDF: "0000:af:00.0", DriverVersion: "550.54.15"}}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch name {
			case "expired":
				obs.ExpiresAt = now
			case "canceled":
				cancel()
			case "invalid_window":
				obs.FinishedAt = start.Add(-time.Second)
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

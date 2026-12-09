package main

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

// Typed fixture tests the report boundary independently of the collector.
func TestNodeMetaXStatusReport(t *testing.T) {
	for _, name := range []string{"complete", "missing_status", "missing_confirmation", "status_before_list", "confirmation_before_status", "confirmation_after_node", "confirmation_expired", "version_mismatch", "missing_both", "unexpected_status", "missing_devices", "duplicate_list_bdf", "wrong_uuid", "foreign_vendor", "foreign_authority", "unexpected_list_memory", "changed_confirmation_model", "changed_confirmation_uuid", "duplicate_status_bdf", "unexpected_status_bdf", "zero_status_memory", "used_exceeds_total", "missing_node_uid", "list_only_wrong_uuid"} {
		t.Run(name, func(t *testing.T) {
			start := time.Now().UTC().Add(-time.Second)
			expires := start.Add(30 * time.Second)
			id := gpuobservation.ReportedGPUIdentity{Vendor: "metax", UUID: "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"}
			first := gpuobservation.AcceleratorCapabilityObservation{Schema: gpuobservation.CapabilityObservationV0, Authority: "UNSIGNED_LOCAL", Vendor: "metax", Source: "mx-smi/-L", SourceVersion: "2.3.1", StartedAt: start, FinishedAt: start.Add(time.Millisecond), ExpiresAt: expires, Devices: []gpuobservation.DeviceCapability{{Model: "MXC500", PCIBDF: "0000:03:00.0", Function: "PF"}, {Identity: &id, Model: "MXC500", PCIBDF: "0000:03:00.1", Function: "VF"}}}
			last := first
			last.Devices = append([]gpuobservation.DeviceCapability(nil), first.Devices...)
			last.StartedAt = start.Add(4 * time.Millisecond)
			last.FinishedAt = start.Add(5 * time.Millisecond)
			last.ExpiresAt = last.StartedAt.Add(30 * time.Second)
			status := gpuobservation.MetaXStatusSnapshot{SourceVersion: "2.3.1", DriverVersion: "2.16.0", MACAVersion: "3.0.0.8", StartedAt: start.Add(2 * time.Millisecond), FinishedAt: start.Add(3 * time.Millisecond), Devices: []gpuobservation.MetaXStatusDevice{{PCIBDF: "0000:03:00.0", TotalBytes: 1<<54 + 1}, {Index: 1, PCIBDF: "0000:03:00.1", TotalBytes: 1 << 36}}}
			obs := gpuobservation.NodeMetaXCapabilityObservation{NodeName: "node-a", NodeUID: "uid-a", NodeResourceVersion: "rv-a", StartedAt: start, FinishedAt: start.Add(6 * time.Millisecond), ExpiresAt: expires, Capabilities: first, Status: &status, ListConfirmation: &last}
			switch name {
			case "missing_both":
				obs.Status, obs.ListConfirmation = nil, nil
			case "missing_status":
				obs.Status = nil
			case "missing_confirmation":
				obs.ListConfirmation = nil
			case "status_before_list":
				status.StartedAt = start
			case "confirmation_before_status":
				last.StartedAt = status.StartedAt
			case "confirmation_after_node":
				last.FinishedAt = obs.FinishedAt.Add(time.Millisecond)
			case "confirmation_expired":
				last.ExpiresAt = start
			case "version_mismatch":
				status.SourceVersion = "2.2.6"
			case "missing_devices":
				obs.Capabilities.Devices = nil
			case "duplicate_list_bdf":
				obs.Capabilities.Devices[1] = obs.Capabilities.Devices[0]
			case "wrong_uuid", "list_only_wrong_uuid":
				obs.Capabilities.Devices[1].Identity = &gpuobservation.ReportedGPUIdentity{Vendor: "metax", UUID: "GPU-cccccccc-0000-1111-2222-bbbbbbbbbbbb"}
				if name == "list_only_wrong_uuid" {
					obs.Status, obs.ListConfirmation = nil, nil
				}
			case "foreign_vendor":
				obs.Capabilities.Vendor = "nvidia"
			case "foreign_authority":
				obs.Capabilities.Authority = "SIGNED"
			case "unexpected_list_memory":
				memory := uint64(1 << 36)
				obs.Capabilities.Devices[0].TotalMemoryBytes = &memory
			case "changed_confirmation_model":
				last.Devices[0].Model = "MXN260"
			case "changed_confirmation_uuid":
				last.Devices[1].Identity = &gpuobservation.ReportedGPUIdentity{Vendor: "metax", UUID: "GPU-cccccccc-0000-1111-2222-bbbbbbbbbbbb"}
			case "duplicate_status_bdf":
				status.Devices[1].PCIBDF = status.Devices[0].PCIBDF
			case "unexpected_status_bdf":
				status.Devices[1].PCIBDF = "0000:04:00.0"
			case "zero_status_memory":
				status.Devices[0].TotalBytes = 0
			case "used_exceeds_total":
				status.Devices[0].UsedBytes = status.Devices[0].TotalBytes + 1
			case "missing_node_uid":
				obs.NodeUID = ""
			}
			var out bytes.Buffer
			err := runNodeMetaXReport(context.Background(), &out, "fixture-build", expectedMetaXFixture, name != "unexpected_status" && name != "list_only_wrong_uuid", func(context.Context, []gpuobservation.MetaXDeviceBinding, time.Duration) (gpuobservation.NodeMetaXCapabilityObservation, error) {
				return obs, nil
			})
			if name == "complete" {
				var report struct {
					Observation gpuobservation.NodeMetaXCapabilityObservation `json:"node_capabilities"`
				}
				if err != nil || json.Unmarshal(out.Bytes(), &report) != nil || report.Observation.Status == nil || report.Observation.ListConfirmation == nil || report.Observation.Status.Devices[0].TotalBytes != 1<<54+1 || !bytes.Contains(out.Bytes(), []byte(`"total_memory_bytes":"18014398509481985"`)) {
					t.Fatalf("invalid report: %s %v", out.String(), err)
				}
				return
			}
			if err == nil || out.Len() != 0 {
				t.Fatalf("invalid status bracket published: err=%v bytes=%d", err, out.Len())
			}
		})
	}
}

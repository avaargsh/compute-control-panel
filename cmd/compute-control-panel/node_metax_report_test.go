package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

const expectedMetaXFixture = "0000:03:00.0,PF,- 0000:03:00.1,VF,GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"

func TestNodeMetaXReport(t *testing.T) {
	for _, name := range []string{"success", "missing", "malformed", "empty_uuid", "vf_without_uuid", "duplicate_bdf", "duplicate_uuid", "oversize", "collector_error", "expired", "canceled", "short_write"} {
		t.Run(name, func(t *testing.T) {
			raw := expectedMetaXFixture
			switch name {
			case "missing":
				raw = ""
			case "malformed":
				raw = "0000:03:00.0,PF,-,extra"
			case "empty_uuid":
				raw = "0000:03:00.0,PF,"
			case "vf_without_uuid":
				raw = "0000:03:00.1,VF,-"
			case "duplicate_bdf":
				raw += " 0000:03:00.0,PF,-"
			case "duplicate_uuid":
				raw += " 0000:03:00.2,VF,GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"
			case "oversize":
				raw = strings.Repeat(" ", (1<<20)+1)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if name == "canceled" {
				cancel()
			}
			calls := 0
			collect := func(ctx context.Context, expected []gpuobservation.MetaXDeviceBinding, ttl time.Duration) (gpuobservation.NodeMetaXCapabilityObservation, error) {
				calls++
				if len(expected) != 2 || expected[0].UUID != "" || expected[0].Function != "PF" || expected[1].Function != "VF" || expected[1].UUID != "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb" || ttl != 30*time.Second {
					t.Fatalf("unexpected binding: %+v %s", expected, ttl)
				}
				if name == "collector_error" {
					return gpuobservation.NodeMetaXCapabilityObservation{}, errors.New("fixture collector failed")
				}
				now := time.Now().UTC()
				start := now.Add(-time.Second)
				obs := gpuobservation.NodeMetaXCapabilityObservation{NodeName: "node-a", NodeUID: "uid-a", NodeResourceVersion: "rv-a", StartedAt: start, FinishedAt: now, ExpiresAt: start.Add(ttl)}
				id := gpuobservation.ReportedGPUIdentity{Vendor: "metax", UUID: expected[1].UUID}
				obs.Capabilities = gpuobservation.AcceleratorCapabilityObservation{Schema: gpuobservation.CapabilityObservationV0, Authority: "UNSIGNED_LOCAL", Vendor: "metax", Source: "mx-smi/-L", SourceVersion: "2.3.1", StartedAt: start, FinishedAt: now, ExpiresAt: obs.ExpiresAt, Devices: []gpuobservation.DeviceCapability{{Identity: &id, Model: "MXC500", Function: "VF", PCIBDF: expected[1].PCIBDF}, {Model: "MXC500", Function: "PF", PCIBDF: expected[0].PCIBDF}}}
				if name == "expired" {
					obs.ExpiresAt = now
				}
				return obs, nil
			}
			var buf bytes.Buffer
			var out io.Writer = &buf
			if name == "short_write" {
				out = metaxShortWriter{}
			}
			err := runNodeMetaXReport(ctx, out, "fixture-build", raw, false, collect)
			if name == "success" {
				var report struct {
					Schema            string                                        `json:"schema"`
					Observation       gpuobservation.NodeMetaXCapabilityObservation `json:"node_capabilities"`
					Pinned            bool                                          `json:"api_node_pinned"`
					Matched           bool                                          `json:"expected_device_set_matched"`
					HardwareVerified  *bool                                         `json:"hardware_verified"`
					CapacityAuthority *bool                                         `json:"capacity_authority"`
					Completeness      *bool                                         `json:"inventory_completeness_verified"`
				}
				if err != nil || calls != 1 || json.Unmarshal(buf.Bytes(), &report) != nil || report.Schema != "ccp.node-metax-capabilities.v0" || !report.Pinned || !report.Matched || report.HardwareVerified == nil || *report.HardwareVerified || report.CapacityAuthority == nil || *report.CapacityAuthority || report.Completeness == nil || *report.Completeness || report.Observation.NodeUID != "uid-a" || len(report.Observation.Capabilities.Devices) != 2 || report.Observation.Capabilities.Devices[1].Identity != nil || report.Observation.Capabilities.Devices[0].TotalMemoryBytes != nil {
					t.Fatalf("invalid report: %s %v", buf.String(), err)
				}
				return
			}
			if name == "short_write" {
				if calls != 1 || !errors.Is(err, io.ErrShortWrite) {
					t.Fatalf("short write: %v", err)
				}
				return
			}
			if err == nil || buf.Len() != 0 {
				t.Fatalf("failed report published: %s %v", buf.String(), err)
			}
			if name == "collector_error" || name == "expired" {
				if calls != 1 {
					t.Fatal("collector not called")
				}
			} else if calls != 0 {
				t.Fatal("invalid configuration reached collector")
			}
			if name == "canceled" && !errors.Is(err, context.Canceled) {
				t.Fatalf("lost cancellation: %v", err)
			}
		})
	}
}

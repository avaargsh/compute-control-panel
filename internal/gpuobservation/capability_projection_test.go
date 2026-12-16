package gpuobservation

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestProjectNVMLCapabilities(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	const ttl = 5 * time.Second
	base := NVMLSnapshot{StartedAt: now.Add(-time.Second), FinishedAt: now, Devices: []NVMLDeviceObservation{{UUID: mxUUID2, TotalBytes: 1<<36 + 1, UsedBytes: 9}, {UUID: mxUUID, TotalBytes: 1 << 36}}}
	got, err := ProjectNVMLCapabilities(now, ttl, []string{mxUUID, mxUUID2}, base)
	if err != nil || got.Schema != CapabilityObservationV0 || got.Authority != "UNSIGNED_LOCAL" || got.Vendor != "nvidia" || got.Source != "nvml" || got.SourceVersion != "" || !got.ExpiresAt.Equal(base.StartedAt.Add(ttl)) || len(got.Devices) != 2 {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	d := got.Devices[1]
	if d.Identity == nil || *d.Identity != (ReportedGPUIdentity{Vendor: "nvidia", UUID: mxUUID2}) || d.TotalMemoryBytes == nil || *d.TotalMemoryBytes != 1<<36+1 || d.Model != "" || d.PCIBDF != "" || d.Function != "" {
		t.Fatalf("invented or changed capability: %+v", d)
	}
	encoded, err := json.Marshal(got)
	if err != nil || !strings.Contains(string(encoded), `"total_memory_bytes":"68719476737"`) || strings.Contains(string(encoded), "used_bytes") {
		t.Fatalf("unexpected wire representation: %s %v", encoded, err)
	}
	if base.Devices[0].UUID != mxUUID2 {
		t.Fatal("input order mutated")
	}
	*got.Devices[1].TotalMemoryBytes = 0
	if base.Devices[0].TotalBytes != 1<<36+1 {
		t.Fatal("projection aliases input")
	}
	for _, tc := range []struct {
		name string
		edit func(*NVMLSnapshot)
	}{
		{"expired", func(s *NVMLSnapshot) { s.StartedAt = now.Add(-ttl) }},
		{"future", func(s *NVMLSnapshot) { s.FinishedAt = now.Add(time.Nanosecond) }},
		{"missing", func(s *NVMLSnapshot) { s.Devices = s.Devices[:1] }},
		{"replacement", func(s *NVMLSnapshot) { s.Devices[1].UUID = "GPU-cccccccc-1234-1234-1234-123456789abc" }},
		{"duplicate", func(s *NVMLSnapshot) { s.Devices[1].UUID = mxUUID2 }},
		{"invalid_memory", func(s *NVMLSnapshot) { s.Devices[1].TotalBytes = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := base
			s.Devices = append([]NVMLDeviceObservation(nil), base.Devices...)
			tc.edit(&s)
			got, err := ProjectNVMLCapabilities(now, ttl, []string{mxUUID, mxUUID2}, s)
			if err == nil || !reflect.DeepEqual(got, AcceleratorCapabilityObservation{}) {
				t.Fatalf("invalid observation projected: %+v %v", got, err)
			}
		})
	}
}

func TestProjectMetaXCapabilities(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	const ttl = 5 * time.Second
	base := MetaXListSnapshot{SourceVersion: "2.3.1", StartedAt: now.Add(-time.Second), FinishedAt: now, Devices: []MetaXListDevice{{Index: 100, Model: "MXC500", PCIBDF: "0000:03:00.0", Function: "PF"}, {Index: 0, Model: "MXC500", PCIBDF: "0000:03:00.1", Function: "VF", UUID: mxUUID}}}
	got, err := ProjectMetaXCapabilities(now, ttl, base)
	if err != nil || got.Schema != CapabilityObservationV0 || got.Authority != "UNSIGNED_LOCAL" || got.Vendor != "metax" || got.Source != "mx-smi/-L" || got.SourceVersion != "2.3.1" || !got.ExpiresAt.Equal(base.StartedAt.Add(ttl)) || len(got.Devices) != 2 {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	vf, pf := got.Devices[0], got.Devices[1]
	if vf.Identity == nil || *vf.Identity != (ReportedGPUIdentity{Vendor: "metax", UUID: mxUUID}) || vf.Model != "MXC500" || vf.PCIBDF != "0000:03:00.1" || vf.Function != "VF" || vf.TotalMemoryBytes != nil || pf.Identity != nil || pf.Function != "PF" || pf.TotalMemoryBytes != nil || pf.PCIBDF != "0000:03:00.0" {
		t.Fatalf("invented or changed capability: %+v", got.Devices)
	}
	if base.Devices[0].Index != 100 {
		t.Fatal("input order mutated")
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"total_memory_bytes", "allocatable", "health", "released", "used_bytes", "driver_version", "numa"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("unobserved or foreign fact emitted: %s", encoded)
		}
	}
	for _, tc := range []struct {
		name string
		edit func(*MetaXListSnapshot)
	}{
		{"expired", func(s *MetaXListSnapshot) { s.StartedAt = now.Add(-ttl) }},
		{"future", func(s *MetaXListSnapshot) { s.FinishedAt = now.Add(time.Nanosecond) }},
		{"unsupported_version", func(s *MetaXListSnapshot) { s.SourceVersion = "unknown" }},
		{"empty", func(s *MetaXListSnapshot) { s.Devices = nil }},
		{"duplicate_index", func(s *MetaXListSnapshot) { s.Devices[0].Index = 0 }},
		{"duplicate_bdf", func(s *MetaXListSnapshot) { s.Devices[0].PCIBDF = s.Devices[1].PCIBDF }},
		{"duplicate_uuid", func(s *MetaXListSnapshot) { s.Devices[0].UUID = mxUUID }},
		{"bad_bdf", func(s *MetaXListSnapshot) { s.Devices[0].PCIBDF = "unknown" }},
		{"bad_model", func(s *MetaXListSnapshot) { s.Devices[0].Model = "MXC500 guessed" }},
		{"invalid_function", func(s *MetaXListSnapshot) { s.Devices[0].Function = "whole" }},
		{"missing_vf_uuid", func(s *MetaXListSnapshot) { s.Devices[1].UUID = "" }},
		{"noncanonical_uuid", func(s *MetaXListSnapshot) { s.Devices[1].UUID = "GPU-" + strings.ToUpper(mxUUID[4:]) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := base
			s.Devices = append([]MetaXListDevice(nil), base.Devices...)
			tc.edit(&s)
			got, err := ProjectMetaXCapabilities(now, ttl, s)
			if err == nil || !reflect.DeepEqual(got, AcceleratorCapabilityObservation{}) {
				t.Fatalf("invalid observation projected: %+v %v", got, err)
			}
		})
	}
}

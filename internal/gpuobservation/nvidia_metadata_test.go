package gpuobservation

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Synthetic CSV rows modeled on documented NVIDIA query fields, not hardware evidence.
const metadataRow = mxUUID + ", 00000000:AF:00.0, NVIDIA H100 PCIe, 550.54.15\n"
const metadataRow2 = mxUUID2 + ", 0000:2b:00.0, NVIDIA A100-SXM4-80GB, 550.54.15\n"

func TestNVIDIAMetadataProjection(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	start := now.Add(-time.Second)
	const ttl = 5 * time.Second
	expected := []string{mxUUID2, mxUUID}
	got, err := projectNVIDIAMetadata(now, ttl, expected, start, now, []byte(metadataRow2+metadataRow))
	if err != nil || got.Schema != CapabilityObservationV0 || got.Authority != "UNSIGNED_LOCAL" || got.Vendor != "nvidia" || got.Source != "nvidia-smi/metadata" || got.SourceVersion != "" || !got.ExpiresAt.Equal(start.Add(ttl)) || len(got.Devices) != 2 {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	d := got.Devices[0]
	if d.Identity == nil || *d.Identity != (ReportedGPUIdentity{Vendor: "nvidia", UUID: mxUUID}) || d.Model != "NVIDIA H100 PCIe" || d.PCIBDF != "0000:af:00.0" || d.DriverVersion != "550.54.15" || d.TotalMemoryBytes != nil || d.Function != "" {
		t.Fatalf("wrong metadata: %+v", d)
	}
	if !reflect.DeepEqual(expected, []string{mxUUID2, mxUUID}) {
		t.Fatal("expected set mutated")
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"total_memory_bytes", "allocatable", "health", "released", "used_bytes", "numa"} {
		if strings.Contains(string(raw), bad) {
			t.Fatalf("unobserved or foreign fact: %s", raw)
		}
	}
	for _, tc := range []struct{ name, raw string }{
		{"empty", ""}, {"missing", metadataRow}, {"duplicate_uuid", metadataRow + strings.Replace(metadataRow2, mxUUID2, mxUUID, 1)},
		{"duplicate_bdf_alias", metadataRow + strings.Replace(metadataRow2, "0000:2b:00.0", "0000:af:00.0", 1)},
		{"bad_bdf", metadataRow + strings.Replace(metadataRow2, "0000:2b:00.0", "0000:2b:20.0", 1)},
		{"oversized_domain", strings.Replace(metadataRow, "00000000:AF", "00010000:AF", 1) + metadataRow2},
		{"different_uuid", metadataRow + strings.Replace(metadataRow2, mxUUID2, "GPU-cccccccc-1234-1234-1234-123456789abc", 1)},
		{"missing_model", strings.Replace(metadataRow, "NVIDIA H100 PCIe", "[N/A]", 1) + metadataRow2},
		{"missing_driver", strings.Replace(metadataRow, "550.54.15", "[N/A]", 1) + metadataRow2},
		{"driver_disagreement", metadataRow + strings.Replace(metadataRow2, "550.54.15", "551.1", 1)},
		{"multiline_model", strings.Replace(metadataRow, "NVIDIA H100 PCIe", "\"NVIDIA\nH100\"", 1) + metadataRow2},
		{"late_error", metadataRow + metadataRow2 + "error\n"},
		{"oversize", strings.Repeat("x", maxOutputBytes+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := projectNVIDIAMetadata(now, ttl, expected, start, now, []byte(tc.raw))
			if err == nil || !reflect.DeepEqual(got, AcceleratorCapabilityObservation{}) {
				t.Fatalf("invalid batch: %+v %v", got, err)
			}
		})
	}
	for _, tc := range []struct {
		name          string
		start, finish time.Time
		ttl           time.Duration
		expected      []string
	}{
		{"exact_expiry", now.Add(-ttl), now, ttl, expected}, {"future", start, now.Add(time.Nanosecond), ttl, expected}, {"reversed", now, start, ttl, expected}, {"zero_time", time.Time{}, now, ttl, expected}, {"ttl_zero", start, now, 0, expected}, {"ttl_too_large", start, now, time.Minute, expected}, {"duplicate_expected", start, now, ttl, []string{mxUUID, mxUUID}}, {"missing_expected", start, now, ttl, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := projectNVIDIAMetadata(now, tc.ttl, tc.expected, tc.start, tc.finish, []byte(metadataRow+metadataRow2))
			if err == nil || !reflect.DeepEqual(got, AcceleratorCapabilityObservation{}) {
				t.Fatalf("invalid configuration: %+v %v", got, err)
			}
		})
	}
}

func TestCollectNVIDIAMetadataCapabilities(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	const ttl = 5 * time.Second
	for _, tc := range []struct {
		name, script string
		ok           bool
	}{
		{"success", "test \"$#\" = 2 && test \"$1\" = '--query-gpu=uuid,pci.bus_id,name,driver_version' && test \"$2\" = '--format=csv,noheader,nounits' || exit 2\nprintf '%s' '" + metadataRow + metadataRow2 + "'", true},
		{"nonzero_exit", "printf '%s' '" + metadataRow + metadataRow2 + "'; exit 3", false},
		{"stderr", "printf '%s' '" + metadataRow + metadataRow2 + "'; echo warning >&2", false},
		{"oversize", "head -c 1048577 /dev/zero", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "smi")
			if err := os.WriteFile(path, []byte("#!/bin/sh\n"+tc.script+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			got, err := CollectNVIDIAMetadataCapabilities(context.Background(), path, []string{mxUUID, mxUUID2}, ttl)
			if tc.ok {
				if err != nil || len(got.Devices) != 2 || got.StartedAt.IsZero() || got.FinishedAt.Before(got.StartedAt) {
					t.Fatalf("got=%+v err=%v", got, err)
				}
			} else if err == nil || !reflect.DeepEqual(got, AcceleratorCapabilityObservation{}) {
				t.Fatalf("partial result: %+v %v", got, err)
			}
		})
	}
	path := filepath.Join(t.TempDir(), "smi")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec sleep 10\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if got, err := CollectNVIDIAMetadataCapabilities(ctx, path, []string{mxUUID, mxUUID2}, ttl); !errors.Is(err, context.DeadlineExceeded) || !reflect.DeepEqual(got, AcceleratorCapabilityObservation{}) {
		t.Fatalf("timeout: %+v %v", got, err)
	}
	if _, err := CollectNVIDIAMetadataCapabilities(context.Background(), "nvidia-smi", []string{mxUUID, mxUUID2}, ttl); err == nil {
		t.Fatal("relative path accepted")
	}
}

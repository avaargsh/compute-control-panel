package gpuobservation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Synthetic rows modeled on the published 2.2.6 and 2.3.1 list formats.
// These UUIDs and device indices are not captured hardware evidence.
const mxUUID = "GPU-aaaaaaaa-1234-1234-1234-123456789abc"
const mxUUID2 = "GPU-bbbbbbbb-1234-1234-1234-123456789abc"
const mxHeader = "mx-smi version: 2.2.6\n"
const mxRow = "GPU#0 MXN260 0000:27:00.0 Available (UUID: " + mxUUID + ")\n"

func TestMetaXSMIList(t *testing.T) {
	for _, tc := range []struct {
		name, raw, version string
		want               []MetaXListDevice
	}{
		{"unclassified", mxHeader + mxRow, "2.2.6", []MetaXListDevice{{Index: 0, Model: "MXN260", PCIBDF: "0000:27:00.0", Function: "UNKNOWN", UUID: mxUUID}}},
		{"virtualized", "mx-smi version: 2.3.1\n\nGPU#100 MXC500 PF 0000:03:00.0 Available\nGPU#1 MXC500 VF 0000:03:00.2 Available (UUID: " + mxUUID2 + ")\nGPU#0 MXC500 VF 0000:03:00.1 Available (UUID: " + mxUUID + ")\n", "2.3.1", []MetaXListDevice{{Index: 0, Model: "MXC500", PCIBDF: "0000:03:00.1", Function: "VF", UUID: mxUUID}, {Index: 1, Model: "MXC500", PCIBDF: "0000:03:00.2", Function: "VF", UUID: mxUUID2}, {Index: 100, Model: "MXC500", PCIBDF: "0000:03:00.0", Function: "PF"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			version, got, err := parseMetaXSMIList([]byte(tc.raw))
			if err != nil || version != tc.version || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("version=%s devices=%+v err=%v", version, got, err)
			}
		})
	}
}

func TestMetaXSMIListRejectsAmbiguity(t *testing.T) {
	for name, raw := range map[string]string{
		"empty": "", "no_rows": mxHeader, "unknown_version": strings.Replace(mxHeader, "2.2.6", "9.9.9", 1) + mxRow,
		"duplicate_index": mxHeader + mxRow + "GPU#0 MXN260 0000:28:00.0 Available (UUID: " + mxUUID2 + ")\n",
		"duplicate_bdf":   mxHeader + mxRow + "GPU#1 MXN260 0000:27:00.0 Available (UUID: " + mxUUID2 + ")\n",
		"duplicate_uuid":  mxHeader + mxRow + "GPU#1 MXN260 0000:28:00.0 Available (UUID: GPU-" + strings.ToUpper(mxUUID[4:]) + ")\n",
		"missing_uuid":    mxHeader + "GPU#0 MXC500 0000:03:00.0 Available\n",
		"vf_missing_uuid": "mx-smi version: 2.3.1\nGPU#0 MXC500 VF 0000:03:00.1 Available\n",
		"bad_bdf":         mxHeader + strings.Replace(mxRow, "27:00.0", "27:ff.8", 1),
		"not_available":   mxHeader + mxRow + "GPU#1 MXC500 VF 0000:03:00.1 Not Available(MetaX Kernel Driver Not Found)\n",
		"late_error":      mxHeader + mxRow + "Sysfs read error\n", "oversize": strings.Repeat("x", maxOutputBytes+1),
	} {
		t.Run(name, func(t *testing.T) {
			v, got, err := parseMetaXSMIList([]byte(raw))
			if err == nil || v != "" || got != nil {
				t.Fatalf("accepted invalid list %s %+v %v", v, got, err)
			}
		})
	}
}

func TestReportedGPUIdentityVendorIsolation(t *testing.T) {
	n, err := NVIDIAReportedIdentity(DeviceObservation{UUID: mxUUID})
	if err != nil {
		t.Fatal(err)
	}
	m, err := (MetaXListDevice{UUID: mxUUID}).ReportedIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if n == m || n.Vendor != "nvidia" || m.Vendor != "metax" || n.UUID != m.UUID {
		t.Fatalf("identity collision: %+v %+v", n, m)
	}
	if _, err := (MetaXListDevice{Function: "PF"}).ReportedIdentity(); err == nil {
		t.Fatal("invented PF UUID")
	}
}

func TestCollectMetaXSMIList(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	for _, tc := range []struct {
		name, script string
		ok           bool
	}{
		{"success", "test \"$#\" = 1 && test \"$1\" = '-L' || exit 2\nprintf '%s' '" + mxHeader + mxRow + "'", true},
		{"partial_exit", "printf '%s' '" + mxHeader + mxRow + "'; exit 3", false},
		{"stderr", "printf '%s' '" + mxHeader + mxRow + "'; echo warning >&2", false},
		{"oversize", "head -c 1048577 /dev/zero", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "mx-smi")
			if err := os.WriteFile(path, []byte("#!/bin/sh\n"+tc.script+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			got, err := CollectMetaXSMIList(context.Background(), path)
			if tc.ok {
				if err != nil || len(got.Devices) != 1 || got.SourceVersion != "2.2.6" || got.StartedAt.IsZero() || got.FinishedAt.Before(got.StartedAt) {
					t.Fatalf("got=%+v err=%v", got, err)
				}
			} else if err == nil || !reflect.DeepEqual(got, MetaXListSnapshot{}) {
				t.Fatalf("partial result %+v %v", got, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := CollectMetaXSMIList(ctx, "/not-used"); !errors.Is(err, context.Canceled) || !reflect.DeepEqual(got, MetaXListSnapshot{}) {
		t.Fatalf("cancel: %+v %v", got, err)
	}
	if _, err := CollectMetaXSMIList(context.Background(), "mx-smi"); err == nil {
		t.Fatal("PATH lookup accepted")
	}
	path := filepath.Join(t.TempDir(), "mx-smi")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec sleep 10\n"), 0700); err != nil {
		t.Fatal(err)
	}
	deadline, stop := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer stop()
	if got, err := CollectMetaXSMIList(deadline, path); !errors.Is(err, context.DeadlineExceeded) || !reflect.DeepEqual(got, MetaXListSnapshot{}) {
		t.Fatalf("timeout: %+v %v", got, err)
	}
}

func TestMetaXListFreshness(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		age  time.Duration
		ok   bool
	}{{"fresh", time.Second, true}, {"exact_expiry", time.Minute, false}, {"expired", time.Minute + time.Nanosecond, false}, {"future", -time.Second, false}} {
		t.Run(tc.name, func(t *testing.T) {
			s := MetaXListSnapshot{StartedAt: now.Add(-tc.age), FinishedAt: now.Add(-tc.age)}
			if s.Fresh(now, time.Minute) != tc.ok {
				t.Fatalf("fresh=%v want %v", s.Fresh(now, time.Minute), tc.ok)
			}
		})
	}
}

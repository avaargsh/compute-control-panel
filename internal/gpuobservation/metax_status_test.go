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

// Synthetic values in the published MX-SMI 2.2.6 and 2.3.1 table layouts.
// Forum threads 522 and 580 provide format evidence, not CCP hardware evidence.
func statusFixture(version string) string {
	header := "| GPU NAME Persistence-M | Bus-id | GPU-Util sGPU-M |\n| Temp Pwr:Usage/Cap Perf | Memory-Usage | GPU-State |\n|====+====+====|\n"
	row := "| 0 MetaX C500 Off | 0000:08:00.0 | 0% Native |\n| 36C 78W / 350W P9 | 858/65536 MiB | Available |\n"
	if version == "2.3.1" {
		header = "| Board Name | GPU Persist-M | Bus-id | GPU-Util sGPU-M |\n| Pwr:Usage/Cap | Temp Perf | Memory-Usage | GPU-State |\n|====+====+====+====|\n"
		row = "| 0 MetaX C500 | 0 N/A | 0000:08:00.0 | 0% Disabled |\n| 78W / 350W | 36C N/A | 858/65536 MiB | Available |\n"
	}
	return "mx-smi version: " + version + "\n\n=================== MetaX System Management Interface Log ===================\nTimestamp : Fri Jun 26 11:23:36 2026\nAttached GPUs : 1\n+----+\n| MX-SMI " + version + " Kernel Mode Driver Version: 2.16.0 |\n| MACA Version: 3.0.0.8 BIOS Version: 1.26.1.0 |\n+----+\n" + header + row + "+----+\n+----+\n| Process: |\n| GPU PID Process Name GPU Memory |\n| Usage(MiB) |\n|====|\n| no process found |\n+----+\n"
}

func TestMetaXStatusParsing(t *testing.T) {
	for _, version := range []string{"2.2.6", "2.3.1"} {
		t.Run(version, func(t *testing.T) {
			got, err := parseMetaXStatus([]byte(statusFixture(version)))
			if err != nil || got.SourceVersion != version || got.DriverVersion != "2.16.0" || got.MACAVersion != "3.0.0.8" || len(got.Devices) != 1 || got.Devices[0] != (MetaXStatusDevice{Index: 0, PCIBDF: "0000:08:00.0", TotalBytes: 65536 << 20, UsedBytes: 858 << 20}) {
				t.Fatalf("invalid status %+v %v", got, err)
			}
		})
	}
	raw := statusFixture("2.3.1")
	for _, tc := range []struct{ name, input string }{
		{"bare_version", strings.Replace(raw, "mx-smi version: ", "", 1)},
		{"malformed_header_border", strings.Replace(raw, "|\n+----+\n| Board Name", "|\n|-invalid header\n| Board Name", 1)},
		{"unknown_version", strings.ReplaceAll(raw, "2.3.1", "2.3.9")},
		{"mismatched_version", strings.Replace(raw, "MX-SMI 2.3.1", "MX-SMI 2.2.6", 1)},
		{"count_mismatch", strings.Replace(raw, "GPUs : 1", "GPUs : 2", 1)},
		{"invalid_bdf", strings.Replace(raw, "08:00.0", "08:20.0", 1)},
		{"invalid_unit", strings.Replace(raw, "MiB | Available", "MB | Available", 1)},
		{"overflow", strings.Replace(raw, "65536", "17592186044416", 1)},
		{"zero", strings.Replace(raw, "858/65536", "0/0", 1)},
		{"used_exceeds_total", strings.Replace(raw, "858/65536", "65537/65536", 1)},
		{"unavailable", strings.Replace(raw, "MiB | Available", "MiB | Not Available", 1)},
		{"truncated", strings.Split(raw, "| Process: |")[0]},
		{"wrong_layout", strings.Replace(raw, "Board Name", "Other Name", 1)},
		{"duplicate_bdf", strings.Replace(strings.Replace(raw, "GPUs : 1", "GPUs : 2", 1), "| Process: |", "| 1 MetaX C500 | 1 N/A | 0000:08:00.0 | 0% Disabled |\n| 78W / 350W | 36C N/A | 858/65536 MiB | Available |\n+----+\n| Process: |", 1)},
		{"duplicate_index", strings.Replace(strings.Replace(raw, "GPUs : 1", "GPUs : 2", 1), "| Process: |", "| 0 MetaX C500 | 0 N/A | 0000:09:00.0 | 0% Disabled |\n| 78W / 350W | 36C N/A | 858/65536 MiB | Available |\n+----+\n| Process: |", 1)},
		{"oversize", strings.Repeat("x", maxOutputBytes+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseMetaXStatus([]byte(tc.input))
			if err == nil || !reflect.DeepEqual(got, MetaXStatusSnapshot{}) {
				t.Fatalf("accepted invalid status %+v %v", got, err)
			}
		})
	}
	t.Run("unknown_maca", func(t *testing.T) {
		got, err := parseMetaXStatus([]byte(strings.Replace(raw, "3.0.0.8", "unknown", 1)))
		if err != nil || got.MACAVersion != "" {
			t.Fatalf("unknown MACA invented: %+v %v", got, err)
		}
	})
}

func TestCollectMetaXStatus(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	for _, name := range []string{"success", "stderr", "nonzero", "timeout", "cancel", "relative"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "mx-smi")
			script := "#!/bin/sh\ntest \"$#\" = 0 || exit 2\nprintf '%s' '" + statusFixture("2.3.1") + "'\n"
			switch name {
			case "stderr":
				script += "echo warning >&2\n"
			case "nonzero":
				script += "exit 3\n"
			case "timeout":
				script = "#!/bin/sh\nexec sleep 10\n"
			}
			if err := os.WriteFile(path, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if name == "timeout" {
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, 100*time.Millisecond)
				defer stop()
			}
			if name == "cancel" {
				cancel()
			}
			if name == "relative" {
				path = "mx-smi"
			}
			got, err := CollectMetaXSMIStatus(ctx, path)
			if name == "success" {
				if err != nil || len(got.Devices) != 1 || got.StartedAt.IsZero() || got.FinishedAt.Before(got.StartedAt) {
					t.Fatalf("bad collection %+v %v", got, err)
				}
				return
			}
			if err == nil || !reflect.DeepEqual(got, MetaXStatusSnapshot{}) {
				t.Fatalf("partial output %+v %v", got, err)
			}
			if name == "timeout" && !errors.Is(err, context.DeadlineExceeded) || name == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("context cause lost %v", err)
			}
		})
	}
}

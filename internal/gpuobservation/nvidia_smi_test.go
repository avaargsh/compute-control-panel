package gpuobservation

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const gpuA = "GPU-12345678-1234-1234-1234-123456789abc"
const gpuB = "GPU-abcdef01-1234-1234-1234-123456789abc"

func TestParseNvidiaSMI(t *testing.T) {
	got, err := parseNvidiaSMI([]byte(gpuB + ", 81920, 0\n" + gpuA + ", 81920, 123\n"))
	if err != nil || len(got) != 2 || got[0] != (DeviceObservation{UUID: gpuA, TotalMiB: 81920, UsedMiB: 123}) || got[1].UUID != gpuB {
		t.Fatalf("observations=%+v error=%v", got, err)
	}
}

func TestParseNvidiaSMIRejectsUnprovenInput(t *testing.T) {
	for name, raw := range map[string]string{
		"empty":          "",
		"no devices":     "No devices were found",
		"duplicate":      gpuA + ", 81920, 0\n" + gpuA + ", 81920, 1",
		"case duplicate": gpuA + ", 81920, 0\nGPU-" + strings.ToUpper(gpuA[4:]) + ", 81920, 1",
		"MIG identity":   "MIG-12345678-1234-1234-1234-123456789abc, 81920, 0",
		"unsupported":    gpuA + ", [N/A], 0",
		"zero total":     gpuA + ", 0, 0",
		"negative":       gpuA + ", 81920, -1",
		"excess used":    gpuA + ", 10, 11",
		"partial result": gpuA + ", 81920, 0\ninvalid",
		"extra field":    gpuA + ", 81920, 0, 1",
		"oversized":      strings.Repeat("x", maxOutputBytes+1),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := parseNvidiaSMI([]byte(raw))
			if err == nil || got != nil {
				t.Fatalf("accepted unproven input: %+v error=%v", got, err)
			}
		})
	}
}

func TestCollectNvidiaSMI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	for _, tc := range []struct {
		name, script string
		wantOK       bool
	}{
		{"success", "test \"$#\" = 2 && test \"$1\" = '--query-gpu=uuid,memory.total,memory.used' && test \"$2\" = '--format=csv,noheader,nounits' || exit 2\nprintf '%s\\n' '" + gpuA + ", 81920, 0'", true},
		{"nonzero exit with valid output", "printf '%s\\n' '" + gpuA + ", 81920, 0'\nexit 1", false},
		{"malformed output", "printf '%s\\n' 'bad'", false},
		{"oversized output", "head -c 1048577 /dev/zero", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "nvidia-smi")
			if err := os.WriteFile(path, []byte("#!/bin/sh\n"+tc.script+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			got, err := CollectNvidiaSMI(context.Background(), path)
			if tc.wantOK {
				if err != nil || len(got.Devices) != 1 || got.StartedAt.IsZero() || got.FinishedAt.Before(got.StartedAt) {
					t.Fatalf("snapshot=%+v error=%v", got, err)
				}
			} else if err == nil || len(got.Devices) != 0 || !got.StartedAt.IsZero() {
				t.Fatalf("partial snapshot accepted: %+v error=%v", got, err)
			}
		})
	}
}

func TestCollectNvidiaSMIRejectsRelativePathAndCanceledContext(t *testing.T) {
	if _, err := CollectNvidiaSMI(context.Background(), "nvidia-smi"); err == nil {
		t.Fatal("accepted PATH lookup")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := CollectNvidiaSMI(ctx, filepath.Join(t.TempDir(), "nvidia-smi")); err == nil || len(got.Devices) != 0 {
		t.Fatalf("canceled collection: %+v error=%v", got, err)
	}
}

func TestBoundedOutputRejectsOversizedCopy(t *testing.T) {
	var out boundedOutput
	source := io.LimitReader(strings.NewReader(strings.Repeat("x", maxOutputBytes+1)), maxOutputBytes+1)
	if _, err := io.Copy(&out, source); err == nil {
		t.Fatal("oversized copy bypassed the output limit")
	}
}

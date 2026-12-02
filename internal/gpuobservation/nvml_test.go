package gpuobservation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const nvmlUUID = "GPU-AAAAAAAA-0000-1111-2222-BBBBBBBBBBBB"

func TestNVMLRecords(t *testing.T) {
	good := nvmlUUID + ",8589934592,1048576,42,0,67,23\n"
	tests := []struct {
		name, raw string
		ok        bool
	}{
		{"positive", good, true}, {"unsupported", nvmlUUID + ",8589934592,0,N/A,N/A,N/A,N/A\n", true},
		{"duplicate", good + strings.ToLower(nvmlUUID[:4]) + nvmlUUID[4:] + ",8589934592,0,42,0,67,23\n", false},
		{"same uuid different case", good + "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb,8589934592,0,42,0,67,23\n", false},
		{"empty", "", false}, {"MIG", strings.Replace(good, "GPU-", "MIG-", 1), false},
		{"zero total", nvmlUUID + ",0,0,42,0,67,23\n", false}, {"used exceeds total", nvmlUUID + ",1,2,42,0,67,23\n", false},
		{"invalid temp", nvmlUUID + ",10,0,-1,0,67,23\n", false}, {"bad ECC", nvmlUUID + ",10,0,42,-1,67,23\n", false},
		{"late malformed", good + "bad\n", false}, {"overflow", nvmlUUID + ",18446744073709551616,0,42,0,67,23\n", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseNVML([]byte(tc.raw))
			if (err == nil) != tc.ok {
				t.Fatalf("got=%+v err=%v", got, err)
			}
			if !tc.ok {
				if len(got) != 0 {
					t.Fatal("partial result")
				}
				return
			}
			if len(got) != 1 || got[0].UUID != "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb" {
				t.Fatalf("got=%+v", got)
			}
			if tc.name == "unsupported" {
				if got[0].TemperatureC != nil || got[0].VolatileUncorrectedECC != nil || got[0].GPUUtilizationPercent != nil || got[0].MemoryActivityPercent != nil {
					t.Fatal("unsupported inferred zero")
				}
			} else if got[0].TemperatureC == nil || *got[0].TemperatureC != 42 || got[0].VolatileUncorrectedECC == nil || *got[0].VolatileUncorrectedECC != 0 {
				t.Fatal("positive missing")
			}
		})
	}
}

func TestNVMLUtilizationRecords(t *testing.T) {
	prefix := nvmlUUID + ",8589934592,1048576,42,0,"
	for _, tc := range []struct {
		name, suffix string
		ok           bool
	}{
		{"measured", "67,23", true},
		{"zero", "0,0", true},
		{"boundary", "100,100", true},
		{"unsupported", "N/A,N/A", true},
		{"mixed unsupported GPU", "N/A,23", false},
		{"mixed unsupported memory", "67,N/A", false},
		{"GPU out of range", "101,23", false},
		{"memory out of range", "67,101", false},
		{"negative", "-1,0", false},
		{"fraction", "3.5,5", false},
		{"overflow", "18446744073709551616,0", false},
		{"truncated", "67", false},
		{"extra", "67,23,0", false},
		{"empty", ",0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := prefix + tc.suffix + "\n"
			got, err := parseNVML([]byte(raw))
			if (err == nil) != tc.ok {
				t.Fatalf("got=%+v err=%v", got, err)
			}
			if !tc.ok {
				if len(got) != 0 {
					t.Fatal("partial result")
				}
				return
			}
			if len(got) != 1 {
				t.Fatal("missing utilization record")
			}
			d := got[0]
			if tc.name == "unsupported" {
				if d.GPUUtilizationPercent != nil || d.MemoryActivityPercent != nil {
					t.Fatal("unsupported was represented as measured")
				}
				return
			}
			if d.GPUUtilizationPercent == nil || d.MemoryActivityPercent == nil ||
				fmt.Sprintf("%d,%d", *d.GPUUtilizationPercent, *d.MemoryActivityPercent) != tc.suffix {
				t.Fatalf("sample lost: %+v", d)
			}
		})
	}
	for _, raw := range []string{
		nvmlUUID + ",8589934592,1048576,42,0\n",
		prefix + "67,23\nGPU-bbbbbbbb-0000-1111-2222-bbbbbbbbbbbb,8589934592,1048576,42,0,101,0\n",
	} {
		if got, err := parseNVML([]byte(raw)); err == nil || len(got) != 0 {
			t.Fatal("legacy or late invalid record accepted")
		}
	}
}

func TestCollectNVML(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		ok           bool
	}{
		{"success", fmt.Sprintf("printf '%%s\\n' '%s,1048576,0,42,0,67,23'", nvmlUUID), true},
		{"partial exit", fmt.Sprintf("printf '%%s\\n' '%s,1048576,0,42,0,67,23'; exit 7", nvmlUUID), false},
		{"oversize", "head -c 1048577 /dev/zero", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "probe")
			if err := os.WriteFile(path, []byte("#!/bin/sh\n"+tc.script+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			got, err := CollectNVML(context.Background(), path)
			if (err == nil) != tc.ok {
				t.Fatalf("got=%+v err=%v", got, err)
			}
			if tc.ok {
				if len(got.Devices) != 1 || got.StartedAt.IsZero() || got.FinishedAt.Before(got.StartedAt) {
					t.Fatal("invalid snapshot")
				}
			} else if len(got.Devices) != 0 || !got.StartedAt.IsZero() {
				t.Fatal("partial snapshot")
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := CollectNVML(ctx, "/does-not-exist"); err == nil || len(got.Devices) != 0 {
		t.Fatal("canceled accepted")
	}
	if _, err := CollectNVML(context.Background(), "relative"); err == nil {
		t.Fatal("relative executable accepted")
	}
}

func TestNVMLRecordLimit(t *testing.T) {
	var records strings.Builder
	for i := 0; i < maxDevices; i++ {
		fmt.Fprintf(&records, "GPU-aaaaaaaa-0000-1111-2222-%012x,10,0,0,0,0,0\n", i)
	}
	got, err := parseNVML([]byte(records.String()))
	if err != nil || len(got) != maxDevices {
		t.Fatalf("exact limit: got %d err=%v", len(got), err)
	}
	fmt.Fprintf(&records, "GPU-aaaaaaaa-0000-1111-2222-%012x,10,0,0,0,0,0\n", maxDevices)
	if got, err := parseNVML([]byte(records.String())); err == nil || len(got) != 0 {
		t.Fatal("oversized device set accepted")
	}
}

func TestNVMLDeadline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probe")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec sleep 10\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	got, err := CollectNVML(ctx, path)
	if !errors.Is(err, context.DeadlineExceeded) || len(got.Devices) != 0 || !got.StartedAt.IsZero() || time.Since(start) > 2*time.Second {
		t.Fatalf("deadline not enforced: got=%+v err=%v elapsed=%v", got, err, time.Since(start))
	}
}

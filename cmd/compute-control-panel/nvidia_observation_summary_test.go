package main

import (
	"bytes"
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

func TestNVIDIAHTMLReadingSummary(t *testing.T) {
	zero, seventy, fifty := uint32(0), uint32(70), uint32(50)
	noECC, fiveECC, oneECC := uint64(0), uint64(5), uint64(1)
	// Unsorted input tests deterministic representative selection for equal
	// proportions and equal raw readings. Measured zero must count.
	devices := []gpuobservation.NVMLDeviceObservation{
		{UUID: "gpu-c", TotalBytes: 200, UsedBytes: 100, GPUUtilizationPercent: &seventy, MemoryActivityPercent: &zero, TemperatureC: &fifty, VolatileUncorrectedECC: &fiveECC},
		{UUID: "gpu-b", TotalBytes: 200, UsedBytes: 0, VolatileUncorrectedECC: &noECC},
		{UUID: "gpu-a", TotalBytes: 100, UsedBytes: 50, GPUUtilizationPercent: &seventy, MemoryActivityPercent: &zero, TemperatureC: &zero, VolatileUncorrectedECC: &oneECC},
		{UUID: "gpu-d", TotalBytes: 100, UsedBytes: 10},
	}
	type expected struct {
		key, value, uuid        string
		measured, missing, ties int
	}
	assertReading := func(t *testing.T, readings []nvidiaHTMLReading, want []expected) {
		t.Helper()
		if len(readings) != len(want) {
			t.Fatalf("got %d summary metrics, want %d", len(readings), len(want))
		}
		for i, r := range readings {
			got := expected{r.Key, r.Value, r.UUID, r.Measured, r.Unsupported, r.Ties}
			if got != want[i] {
				t.Errorf("summary %s: got %+v want %+v", r.Key, got, want[i])
			}
		}
	}
	assertReading(t, summarizeNVIDIAHTMLReadings(devices), []expected{
		{"framebuffer", "约 50.00%", "gpu-a", 4, 0, 2},
		{"gpu", "70%", "gpu-a", 2, 2, 2},
		{"memory-activity", "0%", "gpu-a", 2, 2, 2},
		{"temperature", "50 °C", "gpu-c", 2, 2, 1},
		{"ecc", "2 条", "gpu-a", 3, 1, 0},
	})

	// No measured optional values are different from a measured zero.
	assertReading(t, summarizeNVIDIAHTMLReadings([]gpuobservation.NVMLDeviceObservation{
		{UUID: "gpu-a", TotalBytes: 100},
	}), []expected{
		{"framebuffer", "约 0.00%", "gpu-a", 1, 0, 1},
		{"gpu", "未支持", "", 0, 1, 0},
		{"memory-activity", "未支持", "", 0, 1, 0},
		{"temperature", "未支持", "", 0, 1, 0},
		{"ecc", "未支持", "", 0, 1, 0},
	})
	assertReading(t, summarizeNVIDIAHTMLReadings([]gpuobservation.NVMLDeviceObservation{
		{UUID: "gpu-a", TotalBytes: 100, GPUUtilizationPercent: &zero, MemoryActivityPercent: &zero, TemperatureC: &zero, VolatileUncorrectedECC: &noECC},
	}), []expected{
		{"framebuffer", "约 0.00%", "gpu-a", 1, 0, 1},
		{"gpu", "0%", "gpu-a", 1, 0, 1},
		{"memory-activity", "0%", "gpu-a", 1, 0, 1},
		{"temperature", "0 °C", "gpu-a", 1, 0, 1},
		{"ecc", "0 条", "", 1, 0, 0},
	})
}

func TestNVIDIAHTMLReadingSummaryExactFramebufferOrder(t *testing.T) {
	// Rounded percentages both read 100.00%, but one ratio is strictly
	// larger. Multiplying uint64 values directly would overflow.
	devices := []gpuobservation.NVMLDeviceObservation{
		{UUID: "gpu-a", TotalBytes: math.MaxUint64, UsedBytes: math.MaxUint64 - 2},
		{UUID: "gpu-z", TotalBytes: math.MaxUint64, UsedBytes: math.MaxUint64 - 1},
	}
	r := summarizeNVIDIAHTMLReadings(devices)[0]
	if r.UUID != "gpu-z" || r.Ties != 1 || r.Value != "约 100.00%" {
		t.Fatalf("ranking used rounded or overflowing arithmetic: %+v", r)
	}
}

func TestNVIDIAHTMLReadingSummaryBrowser(t *testing.T) {
	const first = "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"
	const second = "GPU-aaaaaaaa-0000-1111-2222-cccccccccccc"
	start := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	gpu, activity, temp, zero := uint32(67), uint32(23), uint32(42), uint32(0)
	eccZero, eccFive := uint64(0), uint64(5)
	comparison := gpuobservation.NVIDIAComparison{
		NVML: gpuobservation.NVMLSnapshot{
			StartedAt: start, FinishedAt: start.Add(time.Second),
			Devices: []gpuobservation.NVMLDeviceObservation{
				{UUID: first, UsedBytes: 1048576, TotalBytes: 8589934592, GPUUtilizationPercent: &gpu, MemoryActivityPercent: &activity, TemperatureC: &temp, VolatileUncorrectedECC: &eccZero},
				{UUID: second, UsedBytes: 0, TotalBytes: 8589934592, TemperatureC: &zero, VolatileUncorrectedECC: &eccFive},
			},
		},
		SMI: gpuobservation.Snapshot{
			StartedAt: start.Add(time.Second), FinishedAt: start.Add(2 * time.Second),
			Devices: []gpuobservation.DeviceObservation{{UUID: first, TotalMiB: 8192, UsedMiB: 17}, {UUID: second, TotalMiB: 8192, UsedMiB: 2}},
		},
	}
	var out bytes.Buffer
	if err := writeNVIDIAHTML(context.Background(), &out, comparison, nil, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), `class="metric reading-card"`) != 5 ||
		!strings.Contains(out.String(), "已测 1 条 · 未支持 1 条") ||
		!strings.Contains(out.String(), "不代表本次新增故障") {
		t.Fatal("missing summary or evidence boundary")
	}
	if chrome := os.Getenv("CCP_TEST_CHROME"); chrome != "" {
		file := filepath.Join(t.TempDir(), "summary.html")
		if err := os.WriteFile(file, out.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "node", "../ccp-console/browser_smoke.cjs", chrome, file, "--nvidia-report")
		log, err := cmd.CombinedOutput()
		if err != nil || !bytes.Contains(log, []byte("installed_nvidia_html_browser=PASS")) {
			t.Fatalf("summary browser: %v\n%s", err, log)
		}
		t.Log(string(log))
	}
}

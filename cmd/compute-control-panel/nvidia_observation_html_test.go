package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

func TestNVIDIAHTMLReport(t *testing.T) {
	const uuid = "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"
	const other = "GPU-aaaaaaaa-0000-1111-2222-cccccccccccc"
	zero32, zero64 := uint32(0), uint64(0)
	start := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	comparison := gpuobservation.NVIDIAComparison{
		NVML: gpuobservation.NVMLSnapshot{
			StartedAt: start, FinishedAt: start.Add(time.Second),
			Devices: []gpuobservation.NVMLDeviceObservation{
				{UUID: uuid, TotalBytes: 8589934592, UsedBytes: 1048576, TemperatureC: &zero32, VolatileUncorrectedECC: &zero64, GPUUtilizationPercent: &zero32, MemoryActivityPercent: &zero32},
				{UUID: other, TotalBytes: 8589934592, UsedBytes: 0},
			},
		},
		SMI: gpuobservation.Snapshot{
			StartedAt: start.Add(time.Second), FinishedAt: start.Add(2 * time.Second),
			Devices: []gpuobservation.DeviceObservation{{UUID: other, TotalMiB: 8192, UsedMiB: 2}, {UUID: uuid, TotalMiB: 8192, UsedMiB: 17}},
		},
	}
	node := &gpuobservation.NodeNVIDIAComparison{
		NodeName: "node<script>alert(1)</script>", NodeUID: "uid<&>", NodeResourceVersion: "node/1",
		StartedAt: start, FinishedAt: start.Add(2 * time.Second), Comparison: comparison,
	}
	var out bytes.Buffer
	if err := writeNVIDIAHTML(context.Background(), &out, comparison, node); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	for _, want := range []string{uuid, other, "uid&lt;&amp;&gt;", "node&lt;script&gt;", "resourceVersion: node/1", "未签名 · 非容量权威", "1048576 / 8589934592 bytes", "17 / 8192 MiB", "2 / 8192 MiB", `value="0" aria-label="NVML GPU utilization percent"`, `value="0" aria-label="NVML memory access activity percent"`, "0 °C", "未支持"} {
		if !strings.Contains(html, want) {
			t.Errorf("report missing %q", want)
		}
	}
	if strings.Contains(html, "<script") || strings.Count(html, "<article class=\"device\"") != 2 || strings.Count(html, "<meter ") != 4 || strings.Count(html, ">未支持</div>") != 4 {
		t.Fatal("unexpected executable content, device count or unsupported metric rendering")
	}
	// The compact comparison must preserve each UUID and nullable readings;
	// the detailed cards remain reachable through fragment-only links.
	for _, expected := range []string{
		`href="#device-` + uuid + `"`, `id="device-` + uuid + `"`,
		`href="#device-` + other + `"`, `id="device-` + other + `"`,
		`href="#gpu-index"`, `id="gpu-index"`, `id="device-index-action"`,
		`<span class="index-value">0%</span>`, `<span class="index-value">未支持</span>`,
		"约 1.00 MiB / 8.00 GiB", "约 0 B / 8.00 GiB",
	} {
		if !strings.Contains(html, expected) {
			t.Errorf("report quick index missing %q", expected)
		}
	}
	if strings.Count(html, `class="index-row"`) != 2 || strings.Count(html, `href="#gpu-index"`) != 3 {
		t.Fatal("one overview row and return link required per observed UUID")
	}
	out.Reset()
	if err := writeNVIDIAHTML(context.Background(), &out, comparison, nil); err != nil || !strings.Contains(out.String(), "无 Kubernetes Node 绑定") || strings.Contains(out.String(), "node/1") {
		t.Fatal("local report must not invent a Node binding", err)
	}
	out.Reset()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := writeNVIDIAHTML(ctx, &out, comparison, node); err == nil || out.Len() != 0 {
		t.Fatal("cancelled report must not emit output")
	}
}

func TestNVIDIAHTMLUnsupportedArguments(t *testing.T) {
	for _, args := range [][]string{{"--html"}, {"--observe-node-gpu", "--html"}, {"--html", "--observe-nvidia"}, {"--observe-nvidia", "--html", "extra"}} {
		stdout, stderr, code := runCLI(t, args)
		if code != 2 || stdout != "" || !strings.Contains(stderr, "unsupported arguments") {
			t.Fatalf("unexpected result for %v: code=%d stdout=%q stderr=%q", args, code, stdout, stderr)
		}
	}
}

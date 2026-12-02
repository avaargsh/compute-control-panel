package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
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
	if err := writeNVIDIAHTML(context.Background(), &out, comparison, node, nil); err != nil {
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
	if err := writeNVIDIAHTML(context.Background(), &out, comparison, nil, nil); err != nil || !strings.Contains(out.String(), "无 Kubernetes Node 绑定") || strings.Contains(out.String(), "node/1") || strings.Contains(out.String(), "reference-summary\"") {
		t.Fatal("local report must not invent a Node binding", err)
	}
	out.Reset()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := writeNVIDIAHTML(ctx, &out, comparison, node, nil); err == nil || out.Len() != 0 {
		t.Fatal("cancelled report must not emit output")
	}
}

func TestNVIDIAHTMLUnsupportedArguments(t *testing.T) {
	for _, args := range [][]string{{"--html"}, {"--observe-node-gpu", "--html", "extra"}, {"--html", "--observe-nvidia"}, {"--observe-nvidia", "--html", "extra"}} {
		stdout, stderr, code := runCLI(t, args)
		if code != 2 || stdout != "" || !strings.Contains(stderr, "unsupported arguments") {
			t.Fatalf("unexpected result for %v: code=%d stdout=%q stderr=%q", args, code, stdout, stderr)
		}
	}
}

func TestScopedNVIDIAHTMLReport(t *testing.T) {
	const uuid = "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"
	const other = "GPU-aaaaaaaa-0000-1111-2222-cccccccccccc"
	start := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	gpu, activity, temperature, ecc := uint32(67), uint32(23), uint32(42), uint64(0)
	zeroTemp, otherECC := uint32(0), uint64(5)
	comparison := gpuobservation.NVIDIAComparison{
		NVML: gpuobservation.NVMLSnapshot{
			StartedAt: start, FinishedAt: start.Add(time.Second),
			Devices: []gpuobservation.NVMLDeviceObservation{
				{UUID: uuid, UsedBytes: 1048576, TotalBytes: 8589934592, GPUUtilizationPercent: &gpu, MemoryActivityPercent: &activity, TemperatureC: &temperature, VolatileUncorrectedECC: &ecc},
				{UUID: other, UsedBytes: 0, TotalBytes: 8589934592, TemperatureC: &zeroTemp, VolatileUncorrectedECC: &otherECC},
			},
		},
		SMI: gpuobservation.Snapshot{StartedAt: start.Add(time.Second), FinishedAt: start.Add(2 * time.Second), Devices: []gpuobservation.DeviceObservation{{UUID: other, UsedMiB: 2, TotalMiB: 8192}, {UUID: uuid, UsedMiB: 17, TotalMiB: 8192}}},
	}
	scoped := gpuobservation.ScopedNodeGPUObservation{
		NodeName: "worker-01", Native: comparison,
		References: gpuobservation.CorrelatedObservation{
			NodeUID: "node-uid", NodeResourceVersion: "node/3", Namespace: "team-scoped",
			Pods: []gpuobservation.PodIdentity{
				{Namespace: "team-scoped", Name: "dra-worker", UID: "dra-uid", ResourceVersion: "pod/8", NodeName: "worker-01"},
				{Namespace: "team-scoped", Name: "gpu-worker", UID: "pod-uid<&>", ResourceVersion: "pod/7", NodeName: "worker-01"},
				{Namespace: "team-scoped", Name: "inference", UID: "inference-uid", ResourceVersion: "pod/9", NodeName: "worker-01"},
			},
			Snapshot: gpuobservation.PodResourceSnapshot{
				StartedAt: start.Add(2 * time.Second), FinishedAt: start.Add(3 * time.Second),
				PluginAssignments: []gpuobservation.PluginAssignment{
					{Namespace: "team-scoped", Pod: "inference", Container: "server", ResourceName: "example.com/gpu", DeviceID: "opaque<script>"},
					{Namespace: "team-scoped", Pod: "gpu-worker", Container: "trainer", ResourceName: "example.com/gpu", DeviceID: "opaque<script>"},
					{Namespace: "team-scoped", Pod: "gpu-worker", Container: "sidecar", ResourceName: "example.com/gpu", DeviceID: "opaque<script>"},
				},
				ClaimReferences: []gpuobservation.ClaimAssignment{
					{Namespace: "team-scoped", Pod: "gpu-worker", Container: "trainer", ClaimNamespace: "team-scoped", ClaimName: "test-claim"},
					{Namespace: "team-scoped", Pod: "dra-worker", Container: "worker", ClaimNamespace: "team-scoped", ClaimName: "dra-claim"},
				},
			},
		},
	}
	var out bytes.Buffer
	if err := writeNVIDIAHTML(context.Background(), &out, comparison, nil, &scoped); err != nil {
		t.Fatal(err)
	}
	report := out.String()
	for _, want := range []string{"worker-01", "node-uid", "resourceVersion: node/3", "team-scoped", "pod-uid&lt;&amp;&gt;", "pod/7", "gpu-worker / trainer", "gpu-worker / sidecar", "example.com/gpu", "opaque&lt;script&gt;", "team-scoped / test-claim", "不映射到上方物理 UUID", "不是 GPU 数量", "2026-12-02T09:00:03Z"} {
		if !strings.Contains(report, want) {
			t.Errorf("scoped report missing %q", want)
		}
	}
	if strings.Contains(report, "<script") || strings.Contains(report, "无 Kubernetes Node 绑定") || strings.Contains(report, "Node 核对区间（UTC）") || strings.Count(report, `class="reference plugin-reference"`) != 3 || strings.Count(report, `class="reference claim-reference"`) != 2 || strings.Count(report, `class="reference pod-identity"`) != 3 {
		t.Fatal("scoped report mixed evidence or invented a scope/time")
	}
	// One card per correlated Pod, not one card per opaque ID; intentionally
	// interleaved references and repeated IDs must stay with their own owner.
	for _, tc := range []struct {
		id, pod, uid    string
		plugins, claims int
	}{
		{"pod-reference-1", "dra-worker", "dra-uid", 0, 1},
		{"pod-reference-2", "gpu-worker", "pod-uid&lt;&amp;&gt;", 2, 1},
		{"pod-reference-3", "inference", "inference-uid", 1, 0},
	} {
		_, rest, ok := strings.Cut(report, `id="`+tc.id+`"`)
		card, _, closed := strings.Cut(rest, "</article>")
		if !ok || !closed || !strings.Contains(card, tc.pod) || !strings.Contains(card, tc.uid) ||
			strings.Count(card, `class="reference plugin-reference"`) != tc.plugins ||
			strings.Count(card, `class="reference claim-reference"`) != tc.claims ||
			!strings.Contains(report, `href="#`+tc.id+`"`) {
			t.Errorf("missing or mis-grouped Pod %s", tc.pod)
		}
	}
	if !strings.Contains(report, `id="workload-index-action"`) || strings.Count(report, `class="workload-index-row"`) != 3 {
		t.Error("missing first-screen workload entry or Pod index")
	}
	// Hosted product smoke supplies Chromium. This checks the exact production
	// renderer with explicit synthetic references, not a physical cluster.
	if chrome := os.Getenv("CCP_TEST_CHROME"); chrome != "" {
		file := filepath.Join(t.TempDir(), "scoped.html")
		if err := os.WriteFile(file, out.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "node", "../ccp-console/browser_smoke.cjs", chrome, file, "--scoped-nvidia-report")
		log, err := cmd.CombinedOutput()
		if err != nil || !bytes.Contains(log, []byte("scoped_nvidia_html_browser=PASS")) {
			t.Fatalf("scoped report browser: %v\n%s", err, log)
		}
		t.Log(string(log))
	}
	for _, tc := range []struct {
		name   string
		mutate func(*gpuobservation.ScopedNodeGPUObservation)
	}{
		{"foreign pod", func(s *gpuobservation.ScopedNodeGPUObservation) { s.References.Pods[0].Namespace = "foreign" }},
		{"duplicate pod", func(s *gpuobservation.ScopedNodeGPUObservation) {
			s.References.Pods = append(s.References.Pods, s.References.Pods[0])
		}},
		{"wrong node", func(s *gpuobservation.ScopedNodeGPUObservation) { s.References.Pods[0].NodeName = "foreign" }},
		{"orphan plugin", func(s *gpuobservation.ScopedNodeGPUObservation) {
			s.References.Snapshot.PluginAssignments[0].Pod = "missing"
		}},
		{"foreign plugin", func(s *gpuobservation.ScopedNodeGPUObservation) {
			s.References.Snapshot.PluginAssignments[0].Namespace = "foreign"
		}},
		{"orphan claim", func(s *gpuobservation.ScopedNodeGPUObservation) {
			s.References.Snapshot.ClaimReferences[0].Pod = "missing"
		}},
		{"foreign claim", func(s *gpuobservation.ScopedNodeGPUObservation) {
			s.References.Snapshot.ClaimReferences[0].ClaimNamespace = "foreign"
		}},
		{"unreferenced pod", func(s *gpuobservation.ScopedNodeGPUObservation) {
			s.References.Pods = append(s.References.Pods, gpuobservation.PodIdentity{Namespace: "team-scoped", Name: "unreferenced", NodeName: "worker-01"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := scoped
			bad.References.Pods = append([]gpuobservation.PodIdentity(nil), scoped.References.Pods...)
			bad.References.Snapshot.PluginAssignments = append([]gpuobservation.PluginAssignment(nil), scoped.References.Snapshot.PluginAssignments...)
			bad.References.Snapshot.ClaimReferences = append([]gpuobservation.ClaimAssignment(nil), scoped.References.Snapshot.ClaimReferences...)
			tc.mutate(&bad)
			var rejected bytes.Buffer
			if err := writeNVIDIAHTML(context.Background(), &rejected, comparison, nil, &bad); err == nil || rejected.Len() != 0 {
				t.Fatal("inconsistent scoped observation must not produce a report")
			}
		})
	}
	out.Reset()
	scoped.References.Pods = nil
	scoped.References.Snapshot.PluginAssignments = nil
	scoped.References.Snapshot.ClaimReferences = nil
	if err := writeNVIDIAHTML(context.Background(), &out, comparison, nil, &scoped); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"未观察到关联 Pod 身份记录", "不能推断设备未分配或已经释放", "不能推断无 DRA 分配"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("empty scoped report missing %q", want)
		}
	}
}

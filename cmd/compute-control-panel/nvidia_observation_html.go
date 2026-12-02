package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"math/bits"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

//go:embed nvidia_observation.html
var nvidiaObservationHTML string

type nvidiaHTMLDevice struct {
	NVML gpuobservation.NVMLDeviceObservation
	SMI  gpuobservation.DeviceObservation
}

// A presentation-only summary of the original NVML samples. UUID identifies
// one representative reading, never an available GPU or a workload owner.
type nvidiaHTMLReading struct {
	Key, Label, Value, Hint, UUID, LinkLabel string
	Measured, Unsupported, Ties              int
}

func compareNVIDIAFramebuffer(a, b gpuobservation.NVMLDeviceObservation) int {
	// Compare the fractions exactly, without rounding or uint64 overflow.
	ah, al := bits.Mul64(a.UsedBytes, b.TotalBytes)
	bh, bl := bits.Mul64(b.UsedBytes, a.TotalBytes)
	if ah < bh || (ah == bh && al < bl) {
		return -1
	}
	if ah == bh && al == bl {
		return 0
	}
	return 1
}

func framebufferPercent(used, total uint64) string {
	return fmt.Sprintf("%.2f", 100*float64(used)/float64(total))
}

func summarizeNVIDIAHTMLReadings(devices []gpuobservation.NVMLDeviceObservation) []nvidiaHTMLReading {
	memory := nvidiaHTMLReading{Key: "framebuffer", Label: "最高显存占用比例", Value: "未支持", Hint: "NVML 已用 / 总字节；不是可分配显存。", LinkLabel: "查看最高读数设备"}
	var best *gpuobservation.NVMLDeviceObservation
	for i := range devices {
		d := &devices[i]
		if d.TotalBytes == 0 || d.UsedBytes > d.TotalBytes {
			memory.Unsupported++
			continue
		}
		memory.Measured++
		if best == nil || compareNVIDIAFramebuffer(*d, *best) > 0 {
			best, memory.Ties = d, 1
		} else if compareNVIDIAFramebuffer(*d, *best) == 0 {
			memory.Ties++
			if d.UUID < best.UUID {
				best = d
			}
		}
	}
	if best != nil {
		memory.Value, memory.UUID = "约 "+framebufferPercent(best.UsedBytes, best.TotalBytes)+"%", best.UUID
	}
	readings := []nvidiaHTMLReading{memory}
	for _, metric := range []struct {
		key, label, unit, hint string
		read                   func(gpuobservation.NVMLDeviceObservation) *uint32
	}{
		{"gpu", "最高 GPU 活动", "%", "单次活动样本，不是时间趋势。", func(d gpuobservation.NVMLDeviceObservation) *uint32 { return d.GPUUtilizationPercent }},
		{"memory-activity", "最高显存访问活动", "%", "访问活动不是显存占用比例。", func(d gpuobservation.NVMLDeviceObservation) *uint32 { return d.MemoryActivityPercent }},
		{"temperature", "最高温度读数", " °C", "原始读数，未应用健康阈值。", func(d gpuobservation.NVMLDeviceObservation) *uint32 { return d.TemperatureC }},
	} {
		r := nvidiaHTMLReading{Key: metric.key, Label: metric.label, Value: "未支持", Hint: metric.hint, LinkLabel: "查看最高读数设备"}
		var max uint32
		for _, d := range devices {
			v := metric.read(d)
			if v == nil {
				r.Unsupported++
				continue
			}
			r.Measured++
			if r.Measured == 1 || *v > max {
				max, r.UUID, r.Ties = *v, d.UUID, 1
			} else if *v == max {
				r.Ties++
				if d.UUID < r.UUID {
					r.UUID = d.UUID
				}
			}
		}
		if r.Measured > 0 {
			r.Value = fmt.Sprintf("%d%s", max, metric.unit)
		}
		readings = append(readings, r)
	}
	ecc := nvidiaHTMLReading{Key: "ecc", Label: "不可纠正 ECC 非零记录", Value: "未支持", Hint: "原始计数大于零的设备记录数，不代表本次新增故障。", LinkLabel: "查看首条非零记录"}
	positive := 0
	for _, d := range devices {
		if d.VolatileUncorrectedECC == nil {
			ecc.Unsupported++
			continue
		}
		ecc.Measured++
		if *d.VolatileUncorrectedECC > 0 {
			positive++
			if ecc.UUID == "" || d.UUID < ecc.UUID {
				ecc.UUID = d.UUID
			}
		}
	}
	if ecc.Measured > 0 {
		ecc.Value = fmt.Sprintf("%d 条", positive)
	}
	return append(readings, ecc)
}

// nvidiaHTMLPod groups existing scoped reference records solely for display.
// Its numeric anchor is local to this report and carries no allocation meaning.
type nvidiaHTMLPod struct {
	Anchor   int
	Identity gpuobservation.PodIdentity
	Plugins  []gpuobservation.PluginAssignment
	Claims   []gpuobservation.ClaimAssignment
}

func groupNVIDIAHTMLPods(scoped *gpuobservation.ScopedNodeGPUObservation) ([]nvidiaHTMLPod, error) {
	if scoped == nil {
		return nil, nil
	}
	fail := func() ([]nvidiaHTMLPod, error) {
		return nil, gpuobservation.MarkFailure(gpuobservation.FailureConflict, errors.New("inconsistent scoped report reference ownership"))
	}
	refs := scoped.References
	pods := make([]nvidiaHTMLPod, 0, len(refs.Pods))
	owners := make(map[string]int, len(refs.Pods))
	for _, pod := range refs.Pods {
		if pod.Namespace != refs.Namespace || pod.NodeName != scoped.NodeName || pod.Deleting {
			return fail()
		}
		if _, exists := owners[pod.Name]; exists {
			return fail()
		}
		owners[pod.Name] = len(pods)
		pods = append(pods, nvidiaHTMLPod{Anchor: len(pods) + 1, Identity: pod})
	}
	for _, ref := range refs.Snapshot.PluginAssignments {
		i, ok := owners[ref.Pod]
		if !ok || ref.Namespace != refs.Namespace {
			return fail()
		}
		pods[i].Plugins = append(pods[i].Plugins, ref)
	}
	for _, ref := range refs.Snapshot.ClaimReferences {
		i, ok := owners[ref.Pod]
		if !ok || ref.Namespace != refs.Namespace || ref.ClaimNamespace != refs.Namespace {
			return fail()
		}
		pods[i].Claims = append(pods[i].Claims, ref)
	}
	for _, pod := range pods {
		if len(pod.Plugins) == 0 && len(pod.Claims) == 0 {
			return fail()
		}
	}
	return pods, nil
}

// Only render the successful, already-compared observation from the CLI.
// The report is an offline document, not a new Console data source or a
// signature. Buffer the template before writing so generation errors cannot
// produce a partially rendered report.
func writeNVIDIAHTML(ctx context.Context, out io.Writer, comparison gpuobservation.NVIDIAComparison, node *gpuobservation.NodeNVIDIAComparison, scoped *gpuobservation.ScopedNodeGPUObservation) error {
	pods, err := groupNVIDIAHTMLPods(scoped)
	if err != nil {
		return err
	}
	smi := make(map[string]gpuobservation.DeviceObservation, len(comparison.SMI.Devices))
	for _, device := range comparison.SMI.Devices {
		smi[device.UUID] = device
	}
	devices := make([]nvidiaHTMLDevice, 0, len(comparison.NVML.Devices))
	for _, device := range comparison.NVML.Devices {
		devices = append(devices, nvidiaHTMLDevice{NVML: device, SMI: smi[device.UUID]})
	}
	report := struct {
		Build      string
		Comparison gpuobservation.NVIDIAComparison
		Node       *gpuobservation.NodeNVIDIAComparison
		Scoped     *gpuobservation.ScopedNodeGPUObservation
		Devices    []nvidiaHTMLDevice
		ScopedPods []nvidiaHTMLPod
		Readings   []nvidiaHTMLReading
	}{buildinfo.Line("compute-control-panel"), comparison, node, scoped, devices, pods, summarizeNVIDIAHTMLReadings(comparison.NVML.Devices)}
	t, err := template.New("nvidia-observation").Funcs(template.FuncMap{
		"utc": func(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) },
		"mem": func(n uint64) string {
			switch {
			case n < 1<<20:
				return fmt.Sprintf("%d B", n)
			case n < 1<<30:
				return fmt.Sprintf("%.2f MiB", float64(n)/float64(1<<20))
			default:
				return fmt.Sprintf("%.2f GiB", float64(n)/float64(1<<30))
			}
		},
		"ratio": framebufferPercent,
	}).Parse(nvidiaObservationHTML)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, report); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err = buf.WriteTo(out)
	return err
}

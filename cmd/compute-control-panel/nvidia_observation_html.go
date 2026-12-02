package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"io"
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
	}{buildinfo.Line("compute-control-panel"), comparison, node, scoped, devices, pods}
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
		"ratio": func(used, total uint64) string {
			return fmt.Sprintf("%.2f", 100*float64(used)/float64(total))
		},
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

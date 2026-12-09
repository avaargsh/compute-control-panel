package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// This opt-in mode uses trusted operator configuration and a Node GET-only
// Kubernetes credential. It adds no listener, signing, or allocation path.
func runNodeNVIDIAObservation(ctx context.Context, out io.Writer, htmlReport bool) error {
	reader, err := provider.NewServiceAccountKubernetesObservationReader(
		os.Getenv("CCP_GPU_API_SERVER"), os.Getenv("CCP_GPU_API_CA_FILE"), os.Getenv("CCP_GPU_API_TOKEN_FILE"))
	if err != nil {
		return gpuobservation.MarkFailure(gpuobservation.FailureAPIConfig, err)
	}
	observation, err := reader.CollectNodeNVIDIAComparison(ctx,
		os.Getenv("CCP_GPU_NODE_NAME"), os.Getenv("CCP_GPU_NODE_UID"),
		os.Getenv("CCP_NVML_PROBE"), os.Getenv("CCP_NVIDIA_SMI"),
		strings.Fields(os.Getenv("CCP_EXPECTED_GPU_UUIDS")))
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if htmlReport {
		return writeNVIDIAHTML(ctx, out, observation.Comparison, &observation, nil)
	}
	return json.NewEncoder(out).Encode(map[string]any{
		"schema":              "ccp.node-nvidia-observation.v1",
		"build":               buildinfo.Line("compute-control-panel"),
		"node_observation":    observation,
		"api_node_pinned":     true,
		"local_host_attested": false,
		"uuid_memory_matched": true,
		"signed":              false,
		"capacity_authority":  false,
	})
}

// runNodeNVIDIACapabilityObservation is explicitly selected; legacy JSON and
// HTML reports retain their existing behavior and schema.
func runNodeNVIDIACapabilityObservation(ctx context.Context, out io.Writer) error {
	reader, err := provider.NewServiceAccountKubernetesObservationReader(
		os.Getenv("CCP_GPU_API_SERVER"), os.Getenv("CCP_GPU_API_CA_FILE"), os.Getenv("CCP_GPU_API_TOKEN_FILE"))
	if err != nil {
		return gpuobservation.MarkFailure(gpuobservation.FailureAPIConfig, err)
	}
	observation, err := reader.CollectNodeNVIDIACapabilities(ctx,
		os.Getenv("CCP_GPU_NODE_NAME"), os.Getenv("CCP_GPU_NODE_UID"),
		os.Getenv("CCP_NVML_PROBE"), os.Getenv("CCP_NVIDIA_SMI"),
		strings.Fields(os.Getenv("CCP_EXPECTED_GPU_UUIDS")), 30*time.Second)
	if err != nil {
		return err
	}
	return writeNodeNVIDIACapabilityReport(ctx, out, buildinfo.Line("compute-control-panel"), observation)
}

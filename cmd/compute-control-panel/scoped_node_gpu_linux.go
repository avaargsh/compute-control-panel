package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

func runScopedNodeGPUObservation(ctx context.Context, out io.Writer, htmlReport bool) error {
	cfg := gpuobservation.ScopedNodeGPUConfig{
		NodeName:      os.Getenv("CCP_GPU_NODE_NAME"),
		NodeUID:       os.Getenv("CCP_GPU_NODE_UID"),
		Namespace:     os.Getenv("CCP_GPU_NAMESPACE"),
		Probe:         os.Getenv("CCP_NVML_PROBE"),
		SMI:           os.Getenv("CCP_NVIDIA_SMI"),
		ExpectedUUIDs: strings.Fields(os.Getenv("CCP_EXPECTED_GPU_UUIDS")),
	}
	socket := os.Getenv("CCP_GPU_PODRESOURCES_SOCKET")
	if !gpuobservation.ValidIdentityScope(cfg.NodeName, cfg.NodeUID, cfg.Namespace) ||
		!filepath.IsAbs(socket) || filepath.Clean(socket) != socket {
		return gpuobservation.MarkFailure(gpuobservation.FailureScopeConfig, errors.New("scoped Node GPU observation requires fixed identity and clean absolute socket path"))
	}
	stat, err := os.Lstat(socket)
	if err != nil || stat.Mode()&os.ModeSocket == 0 {
		return gpuobservation.MarkFailure(gpuobservation.FailureSocketConfig, errors.New("PodResources endpoint is not a filesystem socket"))
	}
	reader, err := provider.NewServiceAccountKubernetesObservationReader(
		os.Getenv("CCP_GPU_API_SERVER"), os.Getenv("CCP_GPU_API_CA_FILE"), os.Getenv("CCP_GPU_API_TOKEN_FILE"))
	if err != nil {
		return gpuobservation.MarkFailure(gpuobservation.FailureAPIConfig, err)
	}
	// Reuse the root-owned kubelet peer check; never accept a runtime UID
	// override. The operator protects the mount and namespace binding.
	observation, err := reader.CollectScopedNodeGPUObservation(ctx, gpuobservation.NewPodResourcesGRPCReader(socket, 0), cfg)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if htmlReport {
		return writeNVIDIAHTML(ctx, out, observation.Native, nil, &observation)
	}
	return json.NewEncoder(out).Encode(map[string]any{
		"schema":              "ccp.scoped-node-gpu-observation.v1",
		"build":               buildinfo.Line("compute-control-panel"),
		"observation":         observation,
		"api_node_pinned":     true,
		"namespace_scoped":    true,
		"local_host_attested": false,
		"signed":              false,
		"capacity_authority":  false,
	})
}

package main

import (
	"context"
	"io"
	"os"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// This opt-in local command reuses the existing pinned Kubernetes reader.
// The independently recorded bindings must come from trusted configuration.
func runNodeMetaXCapabilityObservation(ctx context.Context, out io.Writer, includeStatus bool) error {
	return runNodeMetaXReport(ctx, out, buildinfo.Line("compute-control-panel"), os.Getenv("CCP_METAX_EXPECTED_BINDINGS"), includeStatus,
		func(ctx context.Context, expected []gpuobservation.MetaXDeviceBinding, ttl time.Duration) (gpuobservation.NodeMetaXCapabilityObservation, error) {
			reader, err := provider.NewServiceAccountKubernetesObservationReader(
				os.Getenv("CCP_GPU_API_SERVER"), os.Getenv("CCP_GPU_API_CA_FILE"), os.Getenv("CCP_GPU_API_TOKEN_FILE"))
			if err != nil {
				return gpuobservation.NodeMetaXCapabilityObservation{}, gpuobservation.MarkFailure(gpuobservation.FailureAPIConfig, err)
			}
			if includeStatus {
				return reader.CollectNodeMetaXCapabilitiesWithStatus(ctx, os.Getenv("CCP_GPU_NODE_NAME"), os.Getenv("CCP_GPU_NODE_UID"), os.Getenv("CCP_METAX_SMI"), expected, ttl)
			}
			return reader.CollectNodeMetaXCapabilities(ctx, os.Getenv("CCP_GPU_NODE_NAME"), os.Getenv("CCP_GPU_NODE_UID"), os.Getenv("CCP_METAX_SMI"), expected, ttl)
		})
}

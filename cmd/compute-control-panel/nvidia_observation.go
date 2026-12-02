package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

// runNVIDIAObservation is local and one-shot: no database, listener, cluster
// credentials, signing or scheduling. A failed comparison emits no report.
func runNVIDIAObservation(ctx context.Context, out io.Writer, htmlReport bool) error {
	observation, err := gpuobservation.CollectNVIDIAComparison(ctx,
		os.Getenv("CCP_NVML_PROBE"), os.Getenv("CCP_NVIDIA_SMI"),
		strings.Fields(os.Getenv("CCP_EXPECTED_GPU_UUIDS")))
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if htmlReport {
		return writeNVIDIAHTML(ctx, out, observation, nil, nil)
	}
	return json.NewEncoder(out).Encode(map[string]any{
		"schema":              "ccp.nvidia-observation.v1",
		"build":               buildinfo.Line("compute-control-panel"),
		"comparison":          observation,
		"uuid_memory_matched": true,
		"signed":              false,
		"capacity_authority":  false,
	})
}

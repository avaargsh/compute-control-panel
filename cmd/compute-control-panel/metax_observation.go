package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

// runMetaXCapabilityObservation is local, one-shot and read-only. The path
// must come from trusted operator configuration. A successful list is not a
// complete inventory, a Node identity binding, or physical GPU evidence.
func runMetaXCapabilityObservation(ctx context.Context, out io.Writer, executable, build string) error {
	const ttl = 30 * time.Second
	snapshot, err := gpuobservation.CollectMetaXSMIList(ctx, executable)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return gpuobservation.MarkFailure(gpuobservation.FailureMetaXSMI, err)
	}
	observation, err := gpuobservation.ProjectMetaXCapabilities(time.Now().UTC(), ttl, snapshot)
	if err != nil {
		return gpuobservation.MarkFailure(gpuobservation.FailureConflict, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := json.Marshal(map[string]any{
		"schema":                          "ccp.metax-capabilities.v0",
		"build":                           build,
		"capabilities":                    observation,
		"api_node_pinned":                 false,
		"local_host_attested":             false,
		"hardware_verified":               false,
		"signed":                          false,
		"capacity_authority":              false,
		"inventory_completeness_verified": false,
	})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(observation.ExpiresAt) {
		return gpuobservation.MarkFailure(gpuobservation.FailureConflict, errors.New("expired MetaX capability report"))
	}
	data = append(data, '\n')
	n, err := out.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}

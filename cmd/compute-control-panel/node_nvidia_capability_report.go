package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

// Only called with the result of a successful pinned Node collection. This
// private, unsigned report keeps the source-specific observations separate.
func writeNodeNVIDIACapabilityReport(ctx context.Context, out io.Writer, build string, observation gpuobservation.NodeNVIDIACapabilityObservation) error {
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		now := time.Now().UTC()
		if observation.StartedAt.IsZero() || observation.FinishedAt.Before(observation.StartedAt) || observation.FinishedAt.After(now) || !now.Before(observation.ExpiresAt) || observation.ExpiresAt.Sub(observation.StartedAt) > 30*time.Second {
			return gpuobservation.MarkFailure(gpuobservation.FailureConflict, errors.New("expired or invalid capability report"))
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	data, err := json.Marshal(map[string]any{
		"schema":              "ccp.node-nvidia-capabilities.v0",
		"build":               build,
		"node_capabilities":   observation,
		"api_node_pinned":     true,
		"local_host_attested": false,
		"uuid_memory_matched": true,
		"signed":              false,
		"capacity_authority":  false,
	})
	if err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	data = append(data, '\n')
	n, err := out.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}

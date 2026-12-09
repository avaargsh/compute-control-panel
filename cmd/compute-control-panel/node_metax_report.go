package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

// runNodeMetaXReport validates independent operator configuration before the
// trusted collector is called. It never obtains expected bindings from the
// current observation or promotes the result to hardware/asset authority.
func runNodeMetaXReport(ctx context.Context, out io.Writer, build, raw string, collect func(context.Context, []gpuobservation.MetaXDeviceBinding, time.Duration) (gpuobservation.NodeMetaXCapabilityObservation, error)) error {
	const ttl = 30 * time.Second
	if ctx == nil || collect == nil {
		return gpuobservation.MarkFailure(gpuobservation.FailureLocalConfig, errors.New("missing MetaX Node collection context"))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	expected, err := gpuobservation.ParseMetaXDeviceBindings(raw)
	if err != nil {
		return gpuobservation.MarkFailure(gpuobservation.FailureMetaXConfig, err)
	}
	observation, err := collect(ctx, expected, ttl)
	if err != nil {
		return err
	}
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		now := time.Now().UTC()
		c := observation.Capabilities
		if observation.StartedAt.IsZero() || observation.FinishedAt.Before(observation.StartedAt) || observation.FinishedAt.After(now) || !now.Before(observation.ExpiresAt) || observation.ExpiresAt.Sub(observation.StartedAt) > ttl || c.StartedAt.Before(observation.StartedAt) || c.FinishedAt.Before(c.StartedAt) || c.FinishedAt.After(observation.FinishedAt) || c.ExpiresAt.Before(observation.ExpiresAt) {
			return gpuobservation.MarkFailure(gpuobservation.FailureConflict, errors.New("expired or inconsistent MetaX Node capability report"))
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	data, err := json.Marshal(map[string]any{
		"schema":                          "ccp.node-metax-capabilities.v0",
		"build":                           build,
		"node_capabilities":               observation,
		"api_node_pinned":                 true,
		"expected_device_set_matched":     true,
		"local_host_attested":             false,
		"hardware_verified":               false,
		"signed":                          false,
		"capacity_authority":              false,
		"inventory_completeness_verified": false,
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

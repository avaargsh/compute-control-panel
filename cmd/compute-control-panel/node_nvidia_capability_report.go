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
	if ctx == nil {
		return gpuobservation.MarkFailure(gpuobservation.FailureLocalConfig, errors.New("missing NVIDIA report context"))
	}
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		now := time.Now().UTC()
		if observation.StartedAt.IsZero() || observation.FinishedAt.Before(observation.StartedAt) || observation.FinishedAt.After(now) || !now.Before(observation.ExpiresAt) || observation.ExpiresAt.Sub(observation.StartedAt) > 30*time.Second {
			return gpuobservation.MarkFailure(gpuobservation.FailureConflict, errors.New("expired or invalid capability report"))
		}
		if !validNodeNVIDIACapabilitySources(observation) {
			return gpuobservation.MarkFailure(gpuobservation.FailureConflict, errors.New("inconsistent NVIDIA capability sources"))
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

// Recheck the projected source contract before publishing the successful
// collection flags. The native/SMI memory comparison itself belongs to the
// collector; this is not an independent physical identity or memory proof.
func validNodeNVIDIACapabilitySources(o gpuobservation.NodeNVIDIACapabilityObservation) bool {
	if o.NodeName == "" || o.NodeUID == "" || o.NodeResourceVersion == "" {
		return false
	}
	validSource := func(c gpuobservation.AcceleratorCapabilityObservation, source string) bool {
		return c.Schema == gpuobservation.CapabilityObservationV0 && c.Authority == "UNSIGNED_LOCAL" &&
			c.Vendor == "nvidia" && c.Source == source &&
			!c.StartedAt.Before(o.StartedAt) && !c.FinishedAt.Before(c.StartedAt) &&
			!c.FinishedAt.After(o.FinishedAt) && !c.ExpiresAt.Before(o.ExpiresAt) && len(c.Devices) > 0
	}
	if !validSource(o.NVML, "nvml") || !validSource(o.Metadata, "nvidia-smi/metadata") ||
		o.Metadata.StartedAt.Before(o.NVML.FinishedAt) || len(o.NVML.Devices) != len(o.Metadata.Devices) {
		return false
	}
	validIdentity := func(d gpuobservation.DeviceCapability) bool {
		if d.Identity == nil {
			return false
		}
		id, err := gpuobservation.NVIDIAReportedIdentity(gpuobservation.DeviceObservation{UUID: d.Identity.UUID})
		return err == nil && id == *d.Identity
	}
	want := make(map[string]bool, len(o.NVML.Devices))
	for _, d := range o.NVML.Devices {
		if !validIdentity(d) || d.TotalMemoryBytes == nil || *d.TotalMemoryBytes == 0 || want[d.Identity.UUID] {
			return false
		}
		want[d.Identity.UUID] = true
	}
	for _, d := range o.Metadata.Devices {
		if !validIdentity(d) || !want[d.Identity.UUID] || d.Model == "" || d.PCIBDF == "" || d.DriverVersion == "" {
			return false
		}
		delete(want, d.Identity.UUID)
	}
	return len(want) == 0
}

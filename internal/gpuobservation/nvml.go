package gpuobservation

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// NVMLDeviceObservation reports raw device signals, not health or capacity.
// A nil optional field means explicitly unsupported; zero is a measured value.
type NVMLDeviceObservation struct {
	UUID                   string
	TotalBytes, UsedBytes  uint64
	TemperatureC           *uint32
	VolatileUncorrectedECC *uint64
	// The two sampled activity percentages come from a single driver query.
	// Memory activity is distinct from framebuffer UsedBytes / TotalBytes.
	GPUUtilizationPercent *uint32
	MemoryActivityPercent *uint32
}

type NVMLSnapshot struct {
	StartedAt, FinishedAt time.Time
	Devices               []NVMLDeviceObservation
}

// CollectNVML invokes a trusted, one-shot native helper without caller arguments.
// Keep potentially blocking driver calls outside the control plane process.
// The deployment must establish binary, dynamic library and device trust.
func CollectNVML(ctx context.Context, executable string) (NVMLSnapshot, error) {
	if !filepath.IsAbs(executable) || filepath.Clean(executable) != executable {
		return NVMLSnapshot{}, errors.New("NVML observer requires clean absolute helper path")
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	started := time.Now().UTC()
	cmd := exec.CommandContext(ctx, executable)
	cmd.WaitDelay = time.Second
	var out boundedOutput
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		if cause := ctx.Err(); cause != nil {
			return NVMLSnapshot{}, cause
		}
		return NVMLSnapshot{}, fmt.Errorf("NVML probe failed: %w", err)
	}
	finished := time.Now().UTC()
	if finished.Before(started) {
		return NVMLSnapshot{}, errors.New("NVML observation clock reversed")
	}
	devices, err := parseNVML(out.buf.Bytes())
	if err != nil {
		return NVMLSnapshot{}, err
	}
	if err := ctx.Err(); err != nil {
		return NVMLSnapshot{}, err
	}
	return NVMLSnapshot{StartedAt: started, FinishedAt: finished, Devices: devices}, nil
}

func parseNVML(raw []byte) ([]NVMLDeviceObservation, error) {
	invalid := errors.New("invalid or incomplete NVML observation")
	if len(raw) == 0 || len(raw) > maxOutputBytes {
		return nil, invalid
	}
	r := csv.NewReader(bytes.NewReader(raw))
	r.FieldsPerRecord = 7
	seen := map[string]bool{}
	var devices []NVMLDeviceObservation
	for {
		f, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil || len(devices) >= maxDevices || !gpuUUID.MatchString(f[0]) {
			return nil, invalid
		}
		uuid := "GPU-" + strings.ToLower(f[0][4:])
		total, e1 := strconv.ParseUint(f[1], 10, 64)
		used, e2 := strconv.ParseUint(f[2], 10, 64)
		if seen[uuid] || e1 != nil || e2 != nil || total == 0 || used > total {
			return nil, invalid
		}
		d := NVMLDeviceObservation{UUID: uuid, TotalBytes: total, UsedBytes: used}
		if f[3] != "N/A" {
			v, e := strconv.ParseUint(f[3], 10, 32)
			if e != nil {
				return nil, invalid
			}
			n := uint32(v)
			d.TemperatureC = &n
		}
		if f[4] != "N/A" {
			v, e := strconv.ParseUint(f[4], 10, 64)
			if e != nil {
				return nil, invalid
			}
			d.VolatileUncorrectedECC = &v
		}
		// NVML returns the pair from one call: both measured or both
		// explicitly unsupported. Reject partial, legacy or invalid records.
		if f[5] != "N/A" || f[6] != "N/A" {
			gpu, e1 := strconv.ParseUint(f[5], 10, 32)
			memory, e2 := strconv.ParseUint(f[6], 10, 32)
			if e1 != nil || e2 != nil || gpu > 100 || memory > 100 {
				return nil, invalid
			}
			gpuPercent, memoryPercent := uint32(gpu), uint32(memory)
			d.GPUUtilizationPercent, d.MemoryActivityPercent = &gpuPercent, &memoryPercent
		}
		seen[uuid] = true
		devices = append(devices, d)
	}
	if len(devices) == 0 {
		return nil, invalid
	}
	sort.Slice(devices, func(i, j int) bool { return devices[i].UUID < devices[j].UUID })
	return devices, nil
}

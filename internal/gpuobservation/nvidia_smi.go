// Package gpuobservation collects unsigned, non-authoritative device observations.
// It does not establish inventory completeness, health, or allocation state.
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
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const maxOutputBytes = 1 << 20
const maxDevices = 4096
const queryTimeout = 5 * time.Second

var gpuUUID = regexp.MustCompile(`^GPU-[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// DeviceObservation reports framebuffer memory in MiB, not schedulable capacity.
type DeviceObservation struct {
	UUID              string
	TotalMiB, UsedMiB uint64
}

// Snapshot bounds the local collection interval. It carries no trusted Node UID,
// source revision, signature, or completeness guarantee.
type Snapshot struct {
	StartedAt, FinishedAt time.Time
	Devices               []DeviceObservation
}

// CollectNvidiaSMI executes a fixed, read-only query using an absolute executable
// path supplied by trusted local configuration, never by a tenant request.
// A deployment must separately establish host visibility and executable trust.
func CollectNvidiaSMI(ctx context.Context, executable string) (Snapshot, error) {
	if !filepath.IsAbs(executable) {
		return Snapshot{}, errors.New("GPU observer requires absolute executable path")
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	start := time.Now().UTC()
	cmd := exec.CommandContext(ctx, executable,
		"--query-gpu=uuid,memory.total,memory.used", "--format=csv,noheader,nounits")
	cmd.WaitDelay = time.Second
	var out boundedOutput
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		if cause := ctx.Err(); cause != nil {
			return Snapshot{}, cause
		}
		return Snapshot{}, fmt.Errorf("GPU query failed: %w", err)
	}
	finish := time.Now().UTC()
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	if finish.Before(start) {
		return Snapshot{}, errors.New("GPU observation clock reversed")
	}
	devices, err := parseNvidiaSMI(out.buf.Bytes())
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{StartedAt: start, FinishedAt: finish, Devices: devices}, nil
}

// Do not embed bytes.Buffer: promoted ReadFrom could bypass Write's limit.
type boundedOutput struct {
	buf bytes.Buffer
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > maxOutputBytes-b.buf.Len() {
		return 0, errors.New("GPU query output exceeds limit")
	}
	return b.buf.Write(p)
}

func parseNvidiaSMI(raw []byte) ([]DeviceObservation, error) {
	if len(raw) == 0 || len(raw) > maxOutputBytes {
		return nil, errors.New("invalid GPU query output size")
	}
	reader := csv.NewReader(bytes.NewReader(raw))
	reader.FieldsPerRecord = 3
	reader.TrimLeadingSpace = true
	seen := make(map[string]bool)
	var devices []DeviceObservation
	for {
		fields, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil || len(devices) >= maxDevices {
			return nil, errors.New("invalid GPU query record or device limit")
		}
		uuid := strings.TrimSpace(fields[0])
		if !gpuUUID.MatchString(uuid) {
			return nil, errors.New("invalid physical GPU UUID")
		}
		uuid = "GPU-" + strings.ToLower(uuid[4:])
		total, totalErr := strconv.ParseUint(strings.TrimSpace(fields[1]), 10, 64)
		used, usedErr := strconv.ParseUint(strings.TrimSpace(fields[2]), 10, 64)
		// Match the downstream byte representation; used <= total also bounds used.
		if seen[uuid] || totalErr != nil || usedErr != nil || total == 0 || total > ^uint64(0)/(1<<20) || used > total {
			return nil, errors.New("duplicate GPU UUID or invalid memory observation")
		}
		seen[uuid] = true
		devices = append(devices, DeviceObservation{UUID: uuid, TotalMiB: total, UsedMiB: used})
	}
	if len(devices) == 0 {
		return nil, errors.New("no GPU observations")
	}
	sort.Slice(devices, func(i, j int) bool { return devices[i].UUID < devices[j].UUID })
	return devices, nil
}

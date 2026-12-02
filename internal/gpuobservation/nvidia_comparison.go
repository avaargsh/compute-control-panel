package gpuobservation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// NVIDIAComparison retains both unsigned local observations. Matching UUIDs
// and total memory do not prove Node identity, device health, inventory
// completeness, occupancy, availability or source authority.
type NVIDIAComparison struct {
	NVML NVMLSnapshot `json:"nvml"`
	SMI  Snapshot     `json:"nvidia_smi"`
}

// CollectNVIDIAComparison compares two independent local executables against
// a separately maintained expected UUID set. The operator is responsible for
// the integrity of both executables, visibility and host identity. The UUID
// slice is borrowed for this synchronous call; do not mutate it concurrently.
// No partial result is returned on failure.
func CollectNVIDIAComparison(ctx context.Context, probe, smi string, expected []string) (NVIDIAComparison, error) {
	if ctx == nil {
		return NVIDIAComparison{}, MarkFailure(FailureLocalConfig, errors.New("missing observation context"))
	}
	if err := validateNVIDIAComparisonConfig(probe, smi, expected); err != nil {
		return NVIDIAComparison{}, MarkFailure(FailureLocalConfig, err)
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	native, err := CollectNVML(ctx, probe)
	if err != nil {
		return NVIDIAComparison{}, MarkFailure(FailureNVML, err)
	}
	cli, err := CollectNvidiaSMI(ctx, smi)
	if err != nil {
		return NVIDIAComparison{}, MarkFailure(FailureSMI, err)
	}
	if cli.StartedAt.Before(native.FinishedAt) {
		return NVIDIAComparison{}, MarkFailure(FailureConflict, errors.New("NVIDIA comparison clock reversed"))
	}
	if err := compareHardwareInventory(expected, native.Devices, cli.Devices); err != nil {
		return NVIDIAComparison{}, MarkFailure(FailureMismatch, err)
	}
	if err := ctx.Err(); err != nil {
		return NVIDIAComparison{}, err
	}
	return NVIDIAComparison{NVML: native, SMI: cli}, nil
}

// Reject locally detectable configuration errors before any observation
// source is contacted; executable and driver trust remains operator-owned.
func validateNVIDIAComparisonConfig(probe, smi string, expected []string) error {
	if !filepath.IsAbs(probe) || filepath.Clean(probe) != probe ||
		!filepath.IsAbs(smi) || filepath.Clean(smi) != smi || probe == smi {
		return errors.New("NVIDIA observation requires distinct clean absolute executable paths")
	}
	if _, err := expectedGPUUUIDSet(expected); err != nil {
		return err
	}
	// Stat follows trusted deployment symlinks (common for vendor tools).
	// Reject obvious local misconfiguration and two aliases of one file.
	// This is not an execution-time integrity guarantee: the operator must
	// protect the executable paths and libraries against replacement.
	native, err := os.Stat(probe)
	if err != nil || !native.Mode().IsRegular() || native.Mode().Perm()&0111 == 0 {
		return errors.New("NVML probe must resolve to a regular executable file")
	}
	cli, err := os.Stat(smi)
	if err != nil || !cli.Mode().IsRegular() || cli.Mode().Perm()&0111 == 0 {
		return errors.New("NVIDIA SMI must resolve to a regular executable file")
	}
	if os.SameFile(native, cli) {
		return errors.New("NVIDIA observation collectors must resolve to different files")
	}
	return nil
}

func expectedGPUUUIDSet(expected []string) (map[string]bool, error) {
	if len(expected) == 0 || len(expected) > maxDevices {
		return nil, errors.New("missing or oversized expected GPU UUID set")
	}
	want := make(map[string]bool, len(expected))
	for _, id := range expected {
		if !gpuUUID.MatchString(id) {
			return nil, errors.New("invalid expected GPU UUID")
		}
		id = "GPU-" + strings.ToLower(id[4:])
		if want[id] {
			return nil, errors.New("duplicate expected GPU UUID")
		}
		want[id] = true
	}
	return want, nil
}

// Compare only independently expected UUIDs and total memory. SMI rounds to
// MiB; allow at most one MiB difference, never compare time-varying usage.
func compareHardwareInventory(expected []string, native []NVMLDeviceObservation, cli []DeviceObservation) error {
	const mib = uint64(1 << 20)
	if len(native) != len(expected) || len(cli) != len(expected) {
		return fmt.Errorf("device count differs from expected inventory")
	}
	want, err := expectedGPUUUIDSet(expected)
	if err != nil {
		return err
	}
	totals := make(map[string]uint64, len(native))
	for _, d := range native {
		if !want[d.UUID] || totals[d.UUID] != 0 || d.TotalBytes == 0 {
			return fmt.Errorf("unexpected, duplicate or invalid NVML device %q", d.UUID)
		}
		totals[d.UUID] = d.TotalBytes
	}
	for _, d := range cli {
		n, ok := totals[d.UUID]
		if !ok || d.TotalMiB == 0 || d.TotalMiB > ^uint64(0)/mib {
			return fmt.Errorf("unexpected, duplicate or invalid SMI device %q", d.UUID)
		}
		delete(totals, d.UUID)
		c := d.TotalMiB * mib
		if (n > c && n-c > mib) || (c > n && c-n > mib) {
			return fmt.Errorf("total memory mismatch for %s: NVML=%d bytes SMI=%d MiB", d.UUID, n, d.TotalMiB)
		}
	}
	return nil
}

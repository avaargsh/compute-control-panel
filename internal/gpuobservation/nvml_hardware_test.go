package gpuobservation

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
)

// Hardware acceptance is opt-in; a CPU fixture cannot certify physical devices.
func TestNVMLHardwareComparison(t *testing.T) {
	if os.Getenv("CCP_NVML_HARDWARE") != "1" {
		t.Skip("requires an explicitly authorized physical NVIDIA test host")
	}
	probe, smi := os.Getenv("CCP_NVML_PROBE"), os.Getenv("CCP_NVIDIA_SMI")
	if probe == "" || smi == "" {
		t.Fatal("CCP_NVML_PROBE and CCP_NVIDIA_SMI must be set")
	}
	expected := strings.Fields(os.Getenv("CCP_EXPECTED_GPU_UUIDS"))
	if len(expected) == 0 {
		t.Fatal("CCP_EXPECTED_GPU_UUIDS must contain independently recorded physical GPU UUIDs")
	}
	native, err := CollectNVML(context.Background(), probe)
	if err != nil {
		t.Fatal(err)
	}
	cli, err := CollectNvidiaSMI(context.Background(), smi)
	if err != nil {
		t.Fatal(err)
	}
	if err := compareHardwareInventory(expected, native.Devices, cli.Devices); err != nil {
		t.Fatal(err)
	}
	// Used memory is time-varying: log both snapshots rather than infer health.
	t.Logf("NVML interval=%s..%s devices=%+v", native.StartedAt, native.FinishedAt, native.Devices)
	t.Logf("SMI interval=%s..%s devices=%+v", cli.StartedAt, cli.FinishedAt, cli.Devices)
	for _, d := range native.Devices {
		if d.TemperatureC != nil {
			t.Logf("%s temperature_c=%d", d.UUID, *d.TemperatureC)
		} else {
			t.Logf("%s temperature_c=unsupported", d.UUID)
		}
		if d.VolatileUncorrectedECC != nil {
			t.Logf("%s volatile_uncorrected_ecc=%d", d.UUID, *d.VolatileUncorrectedECC)
		} else {
			t.Logf("%s volatile_uncorrected_ecc=unsupported", d.UUID)
		}
	}
}

func TestCompareHardwareInventory(t *testing.T) {
	const a = "GPU-12345678-1234-1234-1234-123456789abc"
	const b = "GPU-22345678-1234-1234-1234-123456789abc"
	const mib = 1 << 20
	native := []NVMLDeviceObservation{{UUID: a, TotalBytes: 8192*mib + mib/2}, {UUID: b, TotalBytes: 4096 * mib}}
	cli := []DeviceObservation{{UUID: b, TotalMiB: 4096}, {UUID: a, TotalMiB: 8192}}
	for _, tc := range []struct {
		name     string
		expected []string
		native   []NVMLDeviceObservation
		cli      []DeviceObservation
		ok       bool
	}{
		{"reordered with rounding", []string{a, b}, native, cli, true},
		{"missing native device", []string{a, b}, native[:1], cli, false},
		{"missing CLI device", []string{a, b}, native, cli[:1], false},
		{"duplicate expected", []string{a, a}, native, cli, false},
		{"different UUID", []string{a, b}, native, []DeviceObservation{{UUID: a, TotalMiB: 8192}, {UUID: a, TotalMiB: 4096}}, false},
		{"memory mismatch", []string{a, b}, native, []DeviceObservation{{UUID: a, TotalMiB: 8190}, {UUID: b, TotalMiB: 4096}}, false},
		{"overflow", []string{a, b}, native, []DeviceObservation{{UUID: a, TotalMiB: ^uint64(0)}, {UUID: b, TotalMiB: 4096}}, false},
		{"empty", nil, nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := compareHardwareInventory(tc.expected, tc.native, tc.cli); (err == nil) != tc.ok {
				t.Fatalf("comparison error=%v want success=%v", err, tc.ok)
			}
		})
	}
}

// Compare only independently expected UUIDs and total memory. SMI rounds to
// MiB; allow at most one MiB difference, never compare time-varying usage.
func compareHardwareInventory(expected []string, native []NVMLDeviceObservation, cli []DeviceObservation) error {
	const mib = uint64(1 << 20)
	if len(expected) == 0 || len(native) != len(expected) || len(cli) != len(expected) {
		return fmt.Errorf("device count differs from expected inventory")
	}
	want := make(map[string]bool, len(expected))
	for _, id := range expected {
		if !gpuUUID.MatchString(id) {
			return fmt.Errorf("invalid expected GPU UUID")
		}
		id = "GPU-" + strings.ToLower(id[4:])
		if want[id] {
			return fmt.Errorf("duplicate expected GPU UUID")
		}
		want[id] = true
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

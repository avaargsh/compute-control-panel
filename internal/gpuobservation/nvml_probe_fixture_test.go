package gpuobservation

import (
	"context"
	"os"
	"testing"
)

// Optional test against a C probe linked to the test-only NVML stub.
func TestNVMLNativeFixture(t *testing.T) {
	path := os.Getenv("CCP_NVML_FIXTURE_PROBE")
	if path == "" {
		t.Skip("requires the compiled test-only NVML probe")
	}
	for _, mode := range []string{"normal", "unsupported", "util-unsupported", "util-idle", "util-boundary", "util-fail", "util-gpu-invalid", "util-memory-invalid", "util-late-fail", "init-fail", "shutdown-fail", "none", "too-many", "late-fail", "memory-fail", "temp-fail", "ecc-fail"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("CCP_NVML_FIXTURE_MODE", mode)
			got, err := CollectNVML(context.Background(), path)
			success := mode == "normal" || mode == "unsupported" || mode == "util-unsupported" || mode == "util-idle" || mode == "util-boundary"
			if (err == nil) != success {
				t.Fatalf("snapshot=%+v err=%v", got, err)
			}
			if !success {
				if len(got.Devices) != 0 || !got.StartedAt.IsZero() {
					t.Fatal("partial result")
				}
				return
			}
			if len(got.Devices) != 1 || got.Devices[0].TotalBytes != 8589934592 || got.Devices[0].UsedBytes != 1048576 {
				t.Fatal("unexpected memory record")
			}
			d := got.Devices[0]
			if mode == "unsupported" {
				if d.TemperatureC != nil || d.VolatileUncorrectedECC != nil {
					t.Fatal("unsupported represented as measured")
				}
			} else if d.TemperatureC == nil || *d.TemperatureC != 42 || d.VolatileUncorrectedECC == nil || *d.VolatileUncorrectedECC != 0 {
				t.Fatal("measured signal lost")
			}
			switch mode {
			case "unsupported", "util-unsupported":
				if d.GPUUtilizationPercent != nil || d.MemoryActivityPercent != nil {
					t.Fatal("unsupported utilization represented as measured")
				}
			default:
				gpu, memory := uint32(67), uint32(23)
				if mode == "util-idle" {
					gpu, memory = 0, 0
				} else if mode == "util-boundary" {
					gpu, memory = 100, 100
				}
				if d.GPUUtilizationPercent == nil || d.MemoryActivityPercent == nil ||
					*d.GPUUtilizationPercent != gpu || *d.MemoryActivityPercent != memory {
					t.Fatal("utilization sample lost")
				}
			}
		})
	}
}

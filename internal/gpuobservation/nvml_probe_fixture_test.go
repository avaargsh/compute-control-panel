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
	for _, mode := range []string{"normal", "unsupported", "init-fail", "shutdown-fail", "none", "too-many", "late-fail", "memory-fail", "temp-fail", "ecc-fail"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("CCP_NVML_FIXTURE_MODE", mode)
			got, err := CollectNVML(context.Background(), path)
			success := mode == "normal" || mode == "unsupported"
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
		})
	}
}

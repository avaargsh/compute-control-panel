package gpuobservation

import (
	"reflect"
	"testing"
	"time"
)

func dcgmTestScrape(version string, at time.Time, samples ...DCGMMetricSample) DCGMWholeGPUScrape {
	return DCGMWholeGPUScrape{
		CollectorID: "exporter-a", CollectorVersion: version, DeviceUUID: "GPU-12345678-1234-1234-1234-123456789ABC",
		Scope: DCGMUnattributedWholeGPU, ObservedAt: at, Samples: samples,
	}
}

func TestDCGMNormalizationVersionParity(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	legacy := dcgmTestScrape("4.8.4", now,
		DCGMMetricSample{"DCGM_FI_DEV_GPU_UTIL", "gauge", "80"},
		DCGMMetricSample{"DCGM_FI_DEV_FB_USED", "gauge", "32768"},
		DCGMMetricSample{"DCGM_FI_DEV_SM_CLOCK", "gauge", "1410"},
		DCGMMetricSample{"DCGM_FI_DEV_MEM_CLOCK", "gauge", "1215"},
		DCGMMetricSample{"DCGM_FI_DEV_TOTAL_ENERGY_CONSUMPTION", "counter", "123456"},
		DCGMMetricSample{"DCGM_FI_DEV_GPU_TEMP", "gauge", "56"},
		DCGMMetricSample{"DCGM_FI_DEV_POWER_USAGE", "gauge", "250.25"},
		DCGMMetricSample{"DCGM_FI_DEV_NVLINK_BANDWIDTH_TOTAL", "gauge", "1.25"},
	)
	legacy.DriverVersionLabel, legacy.DriverVersion = "DCGM_FI_DRIVER_VERSION", "580.1"
	modern := dcgmTestScrape("4.9.0", now,
		DCGMMetricSample{"DCGM_FI_DEV_GPU_UTIL_RATIO", "gauge", "0.80"},
		DCGMMetricSample{"DCGM_FI_DEV_FB_USED_BYTES", "gauge", "34359738368"},
		DCGMMetricSample{"DCGM_FI_DEV_SM_CLOCK_HERTZ", "gauge", "1.41e9"},
		DCGMMetricSample{"DCGM_FI_DEV_MEMORY_CLOCK_HERTZ", "gauge", "1215000000"},
		DCGMMetricSample{"DCGM_FI_DEV_GPU_ENERGY_JOULES_TOTAL", "counter", "123.456"},
		DCGMMetricSample{"DCGM_FI_DEV_GPU_TEMP_CELSIUS", "gauge", "56"},
		DCGMMetricSample{"DCGM_FI_DEV_BOARD_POWER_WATTS", "gauge", "250.25"},
		DCGMMetricSample{"DCGM_FI_DEV_NVLINK_THROUGHPUT_BYTES_PER_SECOND", "gauge", "1250000"},
		DCGMMetricSample{"DCGM_FI_DEV_FB_CAPACITY_BYTES", "gauge", "68719476736"},
	)
	modern.DriverVersionLabel, modern.DriverVersion = "DCGM_FI_SYSTEM_DRIVER_VERSION", "580.1"
	want := map[string]string{
		"ccp_gpu_utilization_ratio":                  "0.8",
		"ccp_gpu_memory_used_bytes":                  "34359738368",
		"ccp_gpu_sm_clock_hertz":                     "1410000000",
		"ccp_gpu_memory_clock_hertz":                 "1215000000",
		"ccp_gpu_energy_joules_total":                "123.456",
		"ccp_gpu_temperature_celsius":                "56",
		"ccp_gpu_power_watts":                        "250.25",
		"ccp_gpu_nvlink_throughput_bytes_per_second": "1250000",
	}
	for _, input := range []DCGMWholeGPUScrape{legacy, modern} {
		got, err := NormalizeDCGMWholeGPU(input, now, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if got.SchemaVersion != DCGMTelemetrySchemaV1 || got.Vendor != "nvidia" || got.DeviceUUID != "GPU-12345678-1234-1234-1234-123456789abc" ||
			got.CollectorVersion != input.CollectorVersion || got.CollectorID != input.CollectorID || got.DriverVersion != "580.1" || got.DriverVersionLabel != input.DriverVersionLabel || !got.ObservedAt.Equal(now) {
			t.Fatalf("lost provenance: %+v", got)
		}
		values := map[string]string{}
		for _, m := range got.Metrics {
			values[m.Name] = m.Value
			found := false
			for _, raw := range input.Samples {
				if m.Raw == raw {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing raw sample: %+v", m)
			}
			if m.Name == "ccp_gpu_energy_joules_total" && (m.Type != "counter" || m.Unit != "joules") {
				t.Fatalf("energy changed semantics: %+v", m)
			}
		}
		expected := map[string]string{}
		for k, v := range want {
			expected[k] = v
		}
		if input.CollectorVersion == "4.9.0" {
			expected["ccp_gpu_memory_total_bytes"] = "68719476736"
		}
		if !reflect.DeepEqual(values, expected) {
			t.Fatalf("%s values=%v want=%v", input.CollectorVersion, values, expected)
		}
		again, err := NormalizeDCGMWholeGPU(input, now, time.Minute)
		if err != nil || !reflect.DeepEqual(again, got) {
			t.Fatal("replay changed normalization or cumulative energy")
		}
	}
}

func TestDCGMNormalizationRejectsAmbiguity(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	base := func() DCGMWholeGPUScrape {
		return dcgmTestScrape("4.9.0", now, DCGMMetricSample{"DCGM_FI_DEV_GPU_UTIL_RATIO", "gauge", "0.8"})
	}
	for _, tc := range []struct {
		name   string
		change func(*DCGMWholeGPUScrape)
	}{
		{"unknown version", func(s *DCGMWholeGPUScrape) { s.CollectorVersion = "4.10.0" }},
		{"legacy name modern version", func(s *DCGMWholeGPUScrape) { s.Samples[0].Name = "DCGM_FI_DEV_GPU_UTIL" }},
		{"mixed aliases", func(s *DCGMWholeGPUScrape) {
			s.Samples = append(s.Samples, DCGMMetricSample{"DCGM_FI_DEV_GPU_UTIL", "gauge", "80"})
		}},
		{"duplicate", func(s *DCGMWholeGPUScrape) { s.Samples = append(s.Samples, s.Samples[0]) }},
		{"unknown metric", func(s *DCGMWholeGPUScrape) { s.Samples[0].Name = "unknown" }},
		{"pod scope", func(s *DCGMWholeGPUScrape) { s.Scope = "pod" }},
		{"MIG scope", func(s *DCGMWholeGPUScrape) { s.Scope = "mig" }},
		{"non UUID", func(s *DCGMWholeGPUScrape) { s.DeviceUUID = "0" }},
		{"collector missing", func(s *DCGMWholeGPUScrape) { s.CollectorID = "" }},
		{"stale", func(s *DCGMWholeGPUScrape) { s.ObservedAt = now.Add(-time.Minute - time.Nanosecond) }},
		{"future", func(s *DCGMWholeGPUScrape) { s.ObservedAt = now.Add(time.Second) }},
		{"wrong driver label", func(s *DCGMWholeGPUScrape) { s.DriverVersionLabel, s.DriverVersion = "DCGM_FI_DRIVER_VERSION", "580" }},
		{"half driver label", func(s *DCGMWholeGPUScrape) { s.DriverVersion = "580" }},
		{"wrong metric type", func(s *DCGMWholeGPUScrape) { s.Samples[0].Type = "counter" }},
		{"ratio greater than one", func(s *DCGMWholeGPUScrape) { s.Samples[0].Value = "1.01" }},
		{"NaN", func(s *DCGMWholeGPUScrape) { s.Samples[0].Value = "NaN" }},
		{"infinity", func(s *DCGMWholeGPUScrape) { s.Samples[0].Value = "+Inf" }},
		{"negative", func(s *DCGMWholeGPUScrape) { s.Samples[0].Value = "-0.1" }},
		{"nondecimal", func(s *DCGMWholeGPUScrape) { s.Samples[0].Value = "1/2" }},
		{"extreme exponent", func(s *DCGMWholeGPUScrape) { s.Samples[0].Value = "1e-99" }},
		{"unsupported blank", func(s *DCGMWholeGPUScrape) {
			s.Samples[0] = DCGMMetricSample{"DCGM_FI_DEV_FB_USED_BYTES", "gauge", "9223372036854775794"}
		}},
		{"floating blank", func(s *DCGMWholeGPUScrape) {
			s.Samples[0] = DCGMMetricSample{"DCGM_FI_DEV_BOARD_POWER_WATTS", "gauge", "140737488355330"}
		}},
		{"fractional byte", func(s *DCGMWholeGPUScrape) {
			s.Samples[0] = DCGMMetricSample{"DCGM_FI_DEV_FB_USED_BYTES", "gauge", "0.5"}
		}},
		{"zero total", func(s *DCGMWholeGPUScrape) {
			s.Samples[0] = DCGMMetricSample{"DCGM_FI_DEV_FB_CAPACITY_BYTES", "gauge", "0"}
		}},
		{"used exceeds total", func(s *DCGMWholeGPUScrape) {
			s.Samples = []DCGMMetricSample{{"DCGM_FI_DEV_FB_USED_BYTES", "gauge", "9"}, {"DCGM_FI_DEV_FB_CAPACITY_BYTES", "gauge", "8"}}
		}},
		{"legacy byte overflow", func(s *DCGMWholeGPUScrape) {
			s.CollectorVersion = "4.8.4"
			s.Samples[0] = DCGMMetricSample{"DCGM_FI_DEV_FB_USED", "gauge", "8796093022208"}
		}},
		{"legacy utilization greater than 100", func(s *DCGMWholeGPUScrape) {
			s.CollectorVersion = "4.8.4"
			s.Samples[0] = DCGMMetricSample{"DCGM_FI_DEV_GPU_UTIL", "gauge", "101"}
		}},
		{"legacy missing capacity alias", func(s *DCGMWholeGPUScrape) {
			s.CollectorVersion = "4.8.4"
			s.Samples[0] = DCGMMetricSample{"DCGM_FI_DEV_FB_CAPACITY_BYTES", "gauge", "68719476736"}
		}},
		{"invalid provenance", func(s *DCGMWholeGPUScrape) { s.CollectorID = "\xff" }},
		{"empty", func(s *DCGMWholeGPUScrape) { s.Samples = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := base()
			tc.change(&s)
			got, err := NormalizeDCGMWholeGPU(s, now, time.Minute)
			if err == nil || !reflect.DeepEqual(got, DCGMNormalizedObservation{}) {
				t.Fatalf("invalid result: %+v %v", got, err)
			}
		})
	}
}

func TestDCGMNormalizationMissingVersusZero(t *testing.T) {
	now := time.Now().UTC()
	s := dcgmTestScrape("4.8.4", now, DCGMMetricSample{"DCGM_FI_DEV_FB_USED", "gauge", "0"})
	got, err := NormalizeDCGMWholeGPU(s, now, time.Minute)
	if err != nil || len(got.Metrics) != 1 || got.Metrics[0].Name != "ccp_gpu_memory_used_bytes" || got.Metrics[0].Value != "0" || got.DriverVersion != "" {
		t.Fatalf("missing metric synthesized or zero lost: %+v %v", got, err)
	}
}

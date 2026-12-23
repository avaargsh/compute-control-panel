package gpuobservation

import (
	"reflect"
	"testing"
	"time"
)

func TestDCGMNormalizationFreshnessBoundary(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	const ttl = time.Minute
	for _, version := range []struct {
		name, metric, value string
	}{
		{"4.8.4", "DCGM_FI_DEV_GPU_UTIL", "80"},
		{"4.9.0", "DCGM_FI_DEV_GPU_UTIL_RATIO", "0.8"},
	} {
		for _, tc := range []struct {
			name string
			age  time.Duration
			ok   bool
		}{
			{"now", 0, true},
			{"just_before_expiry", ttl - time.Nanosecond, true},
			{"exact_expiry", ttl, false},
			{"after_expiry", ttl + time.Nanosecond, false},
			{"future", -time.Nanosecond, false},
		} {
			t.Run(version.name+"/"+tc.name, func(t *testing.T) {
				s := DCGMWholeGPUScrape{
					CollectorID: "synthetic-test", CollectorVersion: version.name,
					DeviceUUID: "GPU-12345678-1234-1234-1234-123456789abc",
					Scope:      DCGMUnattributedWholeGPU, ObservedAt: now.Add(-tc.age),
					Samples: []DCGMMetricSample{{Name: version.metric, Type: "gauge", Value: version.value}},
				}
				got, err := NormalizeDCGMWholeGPU(s, now, ttl)
				if !tc.ok {
					if err == nil || !reflect.DeepEqual(got, DCGMNormalizedObservation{}) {
						t.Fatalf("expired or future observation was published: %+v, err=%v", got, err)
					}
					return
				}
				if err != nil || len(got.Metrics) != 1 || got.Metrics[0].Value != "0.8" || !got.ObservedAt.Equal(s.ObservedAt) {
					t.Fatalf("valid observation rejected or changed: %+v, err=%v", got, err)
				}
			})
		}
	}
}

package gpuobservation

import (
	"fmt"
	"testing"
)

func TestNvidiaSMIMemoryByteBounds(t *testing.T) {
	const maxMiB = ^uint64(0) / (1 << 20)
	for _, tc := range []struct {
		name        string
		total, used uint64
		ok          bool
	}{
		{"normal_64GiB", 65536, 0, true},
		{"largest_convertible", maxMiB, maxMiB, true},
		{"total_overflow", maxMiB + 1, 0, false},
		{"used_and_total_overflow", maxMiB + 1, maxMiB + 1, false},
		{"max_uint64", ^uint64(0), 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Synthetic parser regression, not vendor output or hardware proof.
			// Prepend a valid device to ensure a bad row discards the whole batch.
			raw := fmt.Sprintf("%s, 65536, 0\n%s, %d, %d\n", gpuA, gpuB, tc.total, tc.used)
			got, err := parseNvidiaSMI([]byte(raw))
			if !tc.ok {
				if err == nil || got != nil {
					t.Fatalf("nonrepresentable byte quantity accepted: %+v err=%v", got, err)
				}
				return
			}
			if err != nil || len(got) != 2 || got[1].TotalMiB != tc.total || got[1].UsedMiB != tc.used {
				t.Fatalf("valid quantity changed: %+v err=%v", got, err)
			}
		})
	}
}

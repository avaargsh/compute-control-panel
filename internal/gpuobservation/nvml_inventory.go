package gpuobservation

import (
	"errors"
	"sort"
	"strings"
	"time"
)

// NVMLUUIDComparison reports differences between a declared list of native
// UUIDs and a raw observation. Matching names do not authenticate a device,
// establish completeness, or prove health, FREE capacity, or release.
type NVMLUUIDComparison struct {
	Matched, Missing, Unexpected []string
}

// CompareDeclaredNVMLUUIDs accepts only canonical NVIDIA whole-GPU UUIDs.
// The caller must independently establish the same Node and trusted mapping
// to native UUIDs; opaque inventory IDs must not be guessed or transformed.
// maxAge bounds the entire observation interval, not just its end.
func CompareDeclaredNVMLUUIDs(now time.Time, declared []string, observed NVMLSnapshot, maxAge time.Duration) (NVMLUUIDComparison, error) {
	fail := func() (NVMLUUIDComparison, error) {
		return NVMLUUIDComparison{}, errors.New("unproven NVML UUID comparison")
	}
	if now.IsZero() || maxAge <= 0 || maxAge > 30*time.Second || observed.StartedAt.IsZero() || observed.FinishedAt.IsZero() || observed.FinishedAt.Before(observed.StartedAt) || observed.FinishedAt.After(now) || !now.Before(observed.StartedAt.Add(maxAge)) || len(declared) == 0 || len(declared) > maxDevices || len(observed.Devices) == 0 || len(observed.Devices) > maxDevices {
		return fail()
	}
	canonical := func(id string) bool { return gpuUUID.MatchString(id) && id[4:] == strings.ToLower(id[4:]) }
	expected := make(map[string]bool, len(declared))
	for _, id := range declared {
		if !canonical(id) || expected[id] {
			return fail()
		}
		expected[id] = true
	}
	seen := make(map[string]bool, len(observed.Devices))
	var out NVMLUUIDComparison
	for _, d := range observed.Devices {
		if !canonical(d.UUID) || seen[d.UUID] || d.TotalBytes == 0 || d.UsedBytes > d.TotalBytes {
			return fail()
		}
		seen[d.UUID] = true
		if expected[d.UUID] {
			out.Matched = append(out.Matched, d.UUID)
		} else {
			out.Unexpected = append(out.Unexpected, d.UUID)
		}
	}
	for id := range expected {
		if !seen[id] {
			out.Missing = append(out.Missing, id)
		}
	}
	sort.Strings(out.Matched)
	sort.Strings(out.Missing)
	sort.Strings(out.Unexpected)
	return out, nil
}

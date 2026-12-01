package gpuobservation

import (
	"reflect"
	"testing"
	"time"
)

func TestCompareDeclaredNVMLUUIDs(t *testing.T) {
	const a = "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"
	const b = "GPU-bbbbbbbb-0000-1111-2222-cccccccccccc"
	const c = "GPU-cccccccc-0000-1111-2222-dddddddddddd"
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	snapshot := func(ids ...string) NVMLSnapshot {
		s := NVMLSnapshot{StartedAt: now.Add(-2 * time.Second), FinishedAt: now.Add(-time.Second)}
		for _, id := range ids {
			s.Devices = append(s.Devices, NVMLDeviceObservation{UUID: id, TotalBytes: 1, UsedBytes: 0})
		}
		return s
	}
	cases := []struct {
		name     string
		declared []string
		obs      NVMLSnapshot
		want     NVMLUUIDComparison
		fail     bool
	}{
		{name: "exact", declared: []string{b, a}, obs: snapshot(a, b), want: NVMLUUIDComparison{Matched: []string{a, b}}},
		{name: "missing and extra", declared: []string{b, a}, obs: snapshot(c, b), want: NVMLUUIDComparison{Matched: []string{b}, Missing: []string{a}, Unexpected: []string{c}}},
		{name: "opaque inventory ID", declared: []string{"gpu-1"}, obs: snapshot(a), fail: true},
		{name: "duplicate declared", declared: []string{a, a}, obs: snapshot(a), fail: true},
		{name: "duplicate observed", declared: []string{a}, obs: snapshot(a, a), fail: true},
		{name: "empty declared", obs: snapshot(a), fail: true},
		{name: "empty observed", declared: []string{a}, obs: snapshot(), fail: true},
		{name: "noncanonical", declared: []string{"GPU-AAAAAAAA-0000-1111-2222-BBBBBBBBBBBB"}, obs: snapshot(a), fail: true},
		{name: "invalid observed", declared: []string{a}, obs: snapshot("MIG-123"), fail: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CompareDeclaredNVMLUUIDs(now, tc.declared, tc.obs, 5*time.Second)
			if (err != nil) != tc.fail || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got=%+v err=%v want=%+v", got, err, tc.want)
			}
		})
	}
	for _, name := range []string{"stale", "future", "reversed", "zero time", "invalid memory", "too many", "age zero", "age too large"} {
		t.Run(name, func(t *testing.T) {
			s := snapshot(a)
			age := 5 * time.Second
			switch name {
			case "stale":
				s.StartedAt = now.Add(-5 * time.Second)
			case "future":
				s.FinishedAt = now.Add(time.Second)
			case "reversed":
				s.StartedAt = now
			case "zero time":
				s.StartedAt = time.Time{}
			case "invalid memory":
				s.Devices[0].UsedBytes = 2
			case "too many":
				s.Devices = make([]NVMLDeviceObservation, maxDevices+1)
			case "age zero":
				age = 0
			case "age too large":
				age = time.Minute
			}
			got, err := CompareDeclaredNVMLUUIDs(now, []string{a}, s, age)
			if err == nil || !reflect.DeepEqual(got, NVMLUUIDComparison{}) {
				t.Fatalf("accepted invalid snapshot: %+v %v", got, err)
			}
		})
	}
}

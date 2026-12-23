package provider

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
)

func TestExactKueueCapacityBytes(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  int64
		ok    bool
	}{
		{"1", 1, true}, {"64Gi", 64 << 30, true}, {"32768Mi", 32 << 30, true},
		{"25769803776", 24 << 30, true}, {"1Ki", 1 << 10, true},
		{"1Ti", 1 << 40, true}, {"1Pi", 1 << 50, true}, {"7Ei", 7 << 60, true},
		{"12k", 12_000, true}, {"64M", 64_000_000, true}, {"64G", 64_000_000_000, true},
		{"1T", 1_000_000_000_000, true}, {"1P", 1_000_000_000_000_000, true},
		{"9E", 9_000_000_000_000_000_000, true},
		{"9223372036854775807", math.MaxInt64, true},
		{"9223372036854775808", 0, false}, {"8Ei", 0, false}, {"10E", 0, false},
		{"9000000000000000Gi", 0, false}, {"0", 0, false}, {"0Gi", 0, false},
		{"", 0, false}, {"-1Gi", 0, false}, {"+1Gi", 0, false}, {"1.5Gi", 0, false},
		{"1e9", 0, false}, {"1000m", 0, false}, {"01", 0, false}, {"1K", 0, false},
		{"1G ", 0, false}, {" 1Gi", 0, false}, {"1GiB", 0, false}, {"NaN", 0, false},
		{"1\x00", 0, false}, {"9999999999999999999999999", 0, false},
	} {
		t.Run(tc.input, func(t *testing.T) {
			got, ok := exactKueueCapacityBytes(tc.input)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("exact capacity %q = (%d,%v), want (%d,%v)", tc.input, got, ok, tc.want, tc.ok)
			}
		})
	}
}

const quotaBytesFixtureResource = "ccp.example.com/memory"

func quotaBytesFixtureMapping() KueueCapacityByteMapping {
	return KueueCapacityByteMapping{ClusterID: "cluster-a", Revision: "mapping-r1", ResourceName: quotaBytesFixtureResource, FlavorName: "gpu-flavor", Unit: "bytes"}
}

func quotaBytesFixtureAssignment(t *testing.T, n int32, charge string) string {
	t.Helper()
	out, err := canonicalReservedAssignments([]kubePodSetAssignment{{
		Name: "main", Count: &n, Flavors: map[string]string{quotaBytesFixtureResource: "gpu-flavor"},
		ResourceUsage: map[string]string{quotaBytesFixtureResource: charge},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func quotaBytesFixture(t *testing.T) KueueV1Beta2QueueBindingCandidate {
	b := previousReservedQueue()
	b.Job = relistAdmittedEvidence()
	b.Job.KueuePodSetAssignmentsJSON = quotaBytesFixtureAssignment(t, 1, "24Gi")
	return KueueV1Beta2QueueBindingCandidate{APIVersion: KueueAPIV1Beta2, Binding: b}
}

func TestCapacityReservationProjectionPinsExactNativeEvidence(t *testing.T) {
	source, mapping := quotaBytesFixture(t), quotaBytesFixtureMapping()
	first, err := AdvanceKueueV1Beta2CapacityReservation(KueueCapacityReservationCandidate{}, source, mapping, 1)
	if err != nil || first.Schema != KueueCapacityReservationV1 ||
		first.Mapping != mapping || first.Source != source || first.PodSet != "main" ||
		first.RawQuantity != "24Gi" || first.ReservedBytes != 24<<30 || first.ReadSequence != 1 {
		t.Fatalf("missing exact source or quota: %+v %v", first, err)
	}
	placed := source
	placed.Binding.Stage = KueuePodPlaced
	placed.Binding.Job.PodScheduled = true
	placed.Binding.Job.PodNodeName = "node-a"
	if got, err := AdvanceKueueV1Beta2CapacityReservation(first, placed, mapping, 2); err != nil || got.ReservedBytes != first.ReservedBytes {
		t.Fatalf("placement changed logical charge: %+v %v", got, err)
	}
	for _, tc := range []struct {
		name   string
		change func(*KueueV1Beta2QueueBindingCandidate, *KueueCapacityByteMapping, *uint64)
	}{
		{"wrong API", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.APIVersion = KueueAPIV1Beta1
		}},
		{"no order", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) { *q = 0 }},
		{"no cluster mapping", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) { m.ClusterID = "" }},
		{"no mapping version", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) { m.Revision = "" }},
		{"unknown unit", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) { m.Unit = "GiB" }},
		{"count masquerading as memory", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			m.ResourceName = "example.com/gpu"
		}},
		{"unqualified name", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			m.ResourceName = "memory"
		}},
		{"bad prefix", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			m.ResourceName = "bad..example/memory"
		}},
		{"wrong flavor", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			m.FlavorName = "other"
		}},
		{"queue UID absent", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.ClusterQueue.UID = ""
		}},
		{"queue RV absent", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.LocalQueue.ResourceVersion = ""
		}},
		{"wrong native queue", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job.KueueClusterQueue = "other"
		}},
		{"wrong tenant", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job.JobTenantID = "other"
		}},
		{"unplaced mismatch", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Stage = KueuePodPlaced
		}},
		{"zero charge", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job.KueuePodSetAssignmentsJSON = quotaBytesFixtureAssignment(t, 1, "0")
		}},
		{"fractional charge", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job.KueuePodSetAssignmentsJSON = quotaBytesFixtureAssignment(t, 1, "1.5Gi")
		}},
		{"overflow", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job.KueuePodSetAssignmentsJSON = quotaBytesFixtureAssignment(t, 1, "8Ei")
		}},
		{"multi pod count", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job.KueuePodSetAssignmentsJSON = quotaBytesFixtureAssignment(t, 2, "24Gi")
		}},
		{"two podsets", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			p := s.Binding.Job.KueuePodSetAssignmentsJSON
			s.Binding.Job.KueuePodSetAssignmentsJSON = p[:len(p)-1] + "," + strings.Replace(p[1:len(p)-1], `"main"`, `"extra"`, 1) + "]"
		}},
		{"duplicate quantity key", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job.KueuePodSetAssignmentsJSON = strings.Replace(s.Binding.Job.KueuePodSetAssignmentsJSON, `"24Gi"`, `"1Gi","ccp.example.com/memory":"24Gi"`, 1)
		}},
		{"extra native field", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job.KueuePodSetAssignmentsJSON = strings.Replace(s.Binding.Job.KueuePodSetAssignmentsJSON, "[{", `[{"untrusted":true,`, 1)
		}},
		{"unknown admission", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job = relistUnknownEvidence()
			s.Binding.Stage = KueueUnproven
		}},
		{"evicted", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job.KueueEvictedCondition.Status = "True"
			s.Binding.Job.KueueEvicted = true
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, q := source, mapping, uint64(2)
			tc.change(&s, &m, &q)
			got, err := AdvanceKueueV1Beta2CapacityReservation(first, s, m, q)
			if err == nil || got != first {
				t.Fatalf("invalid read replaced reservation: %+v %v", got, err)
			}
			got, err = AdvanceKueueV1Beta2CapacityReservation(KueueCapacityReservationCandidate{}, s, m, q)
			if err == nil || got != (KueueCapacityReservationCandidate{}) {
				t.Fatalf("invalid read opened reservation: %+v %v", got, err)
			}
		})
	}
}

func TestCapacityReservationRecoveryNeverAddsOrReturnsBudget(t *testing.T) {
	s, m := quotaBytesFixture(t), quotaBytesFixtureMapping()
	first, err := AdvanceKueueV1Beta2CapacityReservation(KueueCapacityReservationCandidate{}, s, m, 8)
	if err != nil {
		t.Fatal(err)
	}
	// Persist and reload the test snapshot into a fresh value. This is not a DB CAS.
	body, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	var prior KueueCapacityReservationCandidate
	if err := json.Unmarshal(body, &prior); err != nil || prior != first {
		t.Fatal("snapshot round trip", err)
	}
	for _, seq := range []uint64{1, 8, 9, 10} {
		got, err := AdvanceKueueV1Beta2CapacityReservation(prior, s, m, seq)
		if err != nil || got.ReservedBytes != 24<<30 || got.ReadSequence != max(prior.ReadSequence, seq) {
			t.Fatalf("replay %d: %+v %v", seq, got, err)
		}
		prior = got
	}
	newer := s
	newer.Binding.Job.KueueWorkload.ResourceVersion = "opaque-new-rv"
	newer.Binding.Job.KueuePodSetAssignmentsJSON = quotaBytesFixtureAssignment(t, 1, "25769803776")
	newer.Binding.ClusterQueue.ResourceVersion = "another-rv"
	got, err := AdvanceKueueV1Beta2CapacityReservation(prior, newer, m, 11)
	if err != nil || got.ReservedBytes != 24<<30 || got.RawQuantity != "25769803776" || got.ReadSequence != 11 {
		t.Fatalf("recovery: %+v %v", got, err)
	}
	prior = got
	for _, tc := range []struct {
		name   string
		change func(*KueueV1Beta2QueueBindingCandidate, *KueueCapacityByteMapping, *uint64)
		want   error
	}{
		{"old changed read", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job.KueueWorkload.ResourceVersion = "earlier"
			*q = 7
		}, ErrStaleKueueRelist},
		{"same sequence queue RV drift", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.ClusterQueue.ResourceVersion = "other"
			*q = 11
		}, ErrStaleKueueRelist},
		{"same RV contradictory quantity spelling", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job.KueuePodSetAssignmentsJSON = quotaBytesFixtureAssignment(t, 1, "24Gi")
		}, ErrRelistInconclusive},
		{"same RV contradictory condition", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job.KueueQuotaCondition.Reason = "changed"
		}, ErrRelistInconclusive},
		{"shrinking quota", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job.KueueWorkload.ResourceVersion = "later"
			s.Binding.Job.KueuePodSetAssignmentsJSON = quotaBytesFixtureAssignment(t, 1, "8Gi")
		}, ErrRelistInconclusive},
		{"expanding quota", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job.KueueWorkload.ResourceVersion = "later"
			s.Binding.Job.KueuePodSetAssignmentsJSON = quotaBytesFixtureAssignment(t, 1, "32Gi")
		}, ErrRelistInconclusive},
		{"successor job", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job.Job.UID = "successor"
			s.Binding.Job.KueueOwnerJobUID = "successor"
			s.Binding.Job.PodOwnerJobUID = "successor"
		}, ErrCrossKueueRelist},
		{"successor workload", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job.KueueWorkload.UID = "successor"
		}, ErrCrossKueueRelist},
		{"queue recreated", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.LocalQueue.UID = "successor"
		}, ErrCrossKueueRelist},
		{"different generation", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job.DesiredGeneration++
			s.Binding.Job.JobDesiredGeneration++
		}, ErrCrossKueueRelist},
		{"different cluster", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			m.ClusterID = "cluster-b"
		}, ErrCrossKueueRelist},
		{"changed mapping revision", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			m.Revision = "mapping-r2"
		}, ErrCrossKueueRelist},
		{"unknown", func(s *KueueV1Beta2QueueBindingCandidate, m *KueueCapacityByteMapping, q *uint64) {
			s.Binding.Job = relistUnknownEvidence()
			s.Binding.Stage = KueueUnproven
		}, ErrInvalidKueueObservation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, q := newer, m, uint64(12)
			tc.change(&s, &m, &q)
			got, err := AdvanceKueueV1Beta2CapacityReservation(prior, s, m, q)
			if !errors.Is(err, tc.want) || got != prior {
				t.Fatalf("unsafe recovery: %+v %v", got, err)
			}
		})
	}
	tampered := prior
	tampered.ReservedBytes = 1
	if got, err := AdvanceKueueV1Beta2CapacityReservation(tampered, newer, m, 12); !errors.Is(err, ErrInvalidKueueObservation) || got != tampered {
		t.Fatalf("tampered snapshot was accepted: %+v %v", got, err)
	}
}

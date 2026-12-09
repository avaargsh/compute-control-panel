package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

const capacityFixtureResource = "ccp.example.com/memory"

// The controlled fixture requests whole GiB only. Accept the exact byte
// integer or the equivalent binary quantity without a float conversion.
// This is NOT a general production Kubernetes quantity parser.
func capacityFixtureChargeMatches(raw string, gib int64) bool {
	return gib > 0 && gib <= 64 &&
		(raw == fmt.Sprintf("%dGi", gib) || raw == strconv.FormatInt(gib<<30, 10))
}

func TestCapacityFixtureChargeMatches(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		gib  int64
		want bool
	}{
		{"24Gi", 24, true}, {"25769803776", 24, true},
		{"40Gi", 40, true}, {"42949672960", 40, true},
		{"48Gi", 48, true}, {"51539607552", 48, true},
		{"24", 24, false}, {"24000Mi", 24, false}, {"25769803775", 24, false},
		{"25769803776m", 24, false}, {"", 24, false}, {"0", 0, false}, {"65Gi", 65, false},
	} {
		t.Run(fmt.Sprintf("%s_%d", tc.raw, tc.gib), func(t *testing.T) {
			if got := capacityFixtureChargeMatches(tc.raw, tc.gib); got != tc.want {
				t.Fatalf("fixture capacity equality = %v, want %v", got, tc.want)
			}
		})
	}
}

// Reads the real v1beta2 controller with a constrained ServiceAccount. The
// admin fixture independently checks global queue counters and synthetic
// ResourceSlice/Pod/Claim state. This test never writes Kubernetes resources.
func TestKueueV1Beta2CapacityQuotaKind(t *testing.T) {
	phase := os.Getenv("CCP_KUEUE_V21_CAP_PHASE")
	if phase == "" {
		t.Skip("requires explicit disposable capacity fixture")
	}
	if os.Getenv("CCP_DISPOSABLE_KIND_SMOKE") != "1" {
		t.Fatal("disposable opt-in required")
	}
	if phase != "before" && phase != "recovered" && phase != "readmitted" {
		t.Fatal("invalid fixture phase")
	}
	candidate, err := NewServiceAccountKueueV1Beta2QueueCandidate(
		os.Getenv("CCP_KUEUE_V21_API"), os.Getenv("CCP_KUEUE_V21_CA"), os.Getenv("CCP_KUEUE_V21_CAP_TOKEN"),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()
	const ns, queue = "ccp-kueue-v21-capacity", "ccp-v21-capacity"
	type fixture struct {
		name, jobUID, workloadUID string
		gib                       int64
	}
	fixtures := []fixture{
		{"cap-a", os.Getenv("CCP_KUEUE_V21_CAP_A"), os.Getenv("CCP_KUEUE_V21_CAP_WA"), 24},
		{"cap-b", os.Getenv("CCP_KUEUE_V21_CAP_B"), os.Getenv("CCP_KUEUE_V21_CAP_WB"), 16},
		{"cap-c", os.Getenv("CCP_KUEUE_V21_CAP_C"), os.Getenv("CCP_KUEUE_V21_CAP_WC"), 32},
	}
	query := func(f fixture) KueueQueueBindingQuery {
		return KueueQueueBindingQuery{
			Job: KubernetesJobQuery{TenantID: "tenant-capacity", WorkloadID: f.name, DesiredGeneration: 7,
				Namespace: ns, JobName: f.name, ExpectedJobUID: f.jobUID},
			LocalQueueName: queue, LocalQueueUID: os.Getenv("CCP_KUEUE_V21_CAP_LQ_UID"),
			ClusterQueueName: queue, ClusterQueueUID: os.Getenv("CCP_KUEUE_V21_CAP_CQ_UID"),
		}
	}
	priorPath := os.Getenv("CCP_KUEUE_V21_CAP_PRIOR")
	if priorPath == "" {
		t.Fatal("missing fixture history path")
	}
	ids := make(map[string]bool)
	for _, f := range fixtures {
		if query(f).validate() != nil || !validPinnedQueueUID(f.workloadUID) ||
			ids[f.jobUID] || ids[f.workloadUID] || f.jobUID == f.workloadUID {
			t.Fatal("invalid or duplicate test identity")
		}
		ids[f.jobUID], ids[f.workloadUID] = true, true
	}
	valid := func(got KueueV1Beta2QueueBindingCandidate, f fixture, reserved bool) bool {
		b, q := got.Binding, query(f)
		j := b.Job
		if got.APIVersion != KueueAPIV1Beta2 || j.Job.Name != f.name || j.Job.UID != f.jobUID ||
			j.Job.Namespace != ns || j.KueueWorkload.UID != f.workloadUID ||
			b.LocalQueue.UID != q.LocalQueueUID || b.ClusterQueue.UID != q.ClusterQueueUID ||
			j.PodScheduled || j.PodNodeName != "" {
			return false
		}
		if !reserved {
			return b.Stage == KueueUnproven && !j.KueueAdmitted && !j.KueueQuotaReserved &&
				j.KueueQuotaCondition.Status == "False" && strings.Contains(j.KueueQuotaCondition.Message, capacityFixtureResource) &&
				j.KueuePodSetAssignmentsJSON == ""
		}
		projection, err := ProjectAdmissionWithoutPlacement(j)
		if err != nil || b.Stage != KueueAdmitted || projection.Phase != "NOT_READY" ||
			projection.Allocated || projection.Active || projection.Ready || projection.Costable || projection.Released {
			return false
		}
		var assignments []kubePodSetAssignment
		return json.Unmarshal([]byte(j.KueuePodSetAssignmentsJSON), &assignments) == nil &&
			len(assignments) == 1 && assignments[0].Flavors[capacityFixtureResource] == queue &&
			capacityFixtureChargeMatches(assignments[0].ResourceUsage[capacityFixtureResource], f.gib)
	}
	read := func(f fixture, reserved bool) KueueV1Beta2QueueBindingCandidate {
		t.Helper()
		for {
			got, err := candidate.ReadBinding(ctx, query(f))
			if err == nil && valid(got, f, reserved) {
				return got
			}
			select {
			case <-ctx.Done():
				t.Fatalf("capacity binding for %s did not converge: %v", f.name, err)
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
	var previous [3]KueueV1Beta2QueueBindingCandidate
	if phase != "before" {
		data, err := os.ReadFile(priorPath)
		if err != nil {
			t.Fatal(err)
		}
		if json.Unmarshal(data, &previous) != nil {
			t.Fatal("invalid fixture history")
		}
		for i, f := range fixtures {
			if !valid(previous[i], f, i < 2) {
				t.Fatal("fixture history does not match exact UID pins")
			}
		}
	}
	var now [3]KueueV1Beta2QueueBindingCandidate
	for i, f := range fixtures {
		if phase == "readmitted" && i == 0 {
			continue // fixture deleted A; there is no release authorization.
		}
		now[i] = read(f, i < 2 || phase == "readmitted")
		if phase != "before" && (i < 2 || phase == "recovered") &&
			now[i].Binding.Job.KueuePodSetAssignmentsJSON != previous[i].Binding.Job.KueuePodSetAssignmentsJSON {
			t.Fatal("unchanged reservation payload drifted")
		}
	}
	if phase == "before" {
		data, err := json.Marshal(now)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(priorPath, data, 0600); err != nil {
			t.Fatal(err)
		}
		previous = now
	}
	// Exercise the same versioned bytes projection on the actual API read.
	// The synthetic mapping is fixture-owned, never inferred from its name.
	mapping := KueueCapacityByteMapping{
		ClusterID: "disposable-kind", Revision: "fixture-capacity-v1",
		ResourceName: capacityFixtureResource, FlavorName: queue, Unit: "bytes",
	}
	for i, f := range fixtures {
		if phase == "readmitted" && i == 0 {
			// A disappeared Workload is not a budget return. Project its
			// prior reservation, and require an inconclusive read to keep it.
			prior, err := AdvanceKueueV1Beta2CapacityReservation(KueueCapacityReservationCandidate{}, previous[i], mapping, 1)
			if err != nil || prior.ReservedBytes != f.gib<<30 {
				t.Fatalf("historical reservation: %+v %v", prior, err)
			}
			got, err := AdvanceKueueV1Beta2CapacityReservation(prior, KueueV1Beta2QueueBindingCandidate{}, mapping, 2)
			if err == nil || got != prior {
				t.Fatalf("missing observation returned budget: %+v %v", got, err)
			}
			continue
		}
		var prior KueueCapacityReservationCandidate
		sequence := uint64(1)
		if phase != "before" && i < 2 {
			var err error
			prior, err = AdvanceKueueV1Beta2CapacityReservation(prior, previous[i], mapping, 1)
			if err != nil || prior.ReservedBytes != f.gib<<30 {
				t.Fatalf("invalid prior capacity for %s: %+v %v", f.name, prior, err)
			}
			sequence = 2
		}
		got, err := AdvanceKueueV1Beta2CapacityReservation(prior, now[i], mapping, sequence)
		if i == 2 && phase != "readmitted" {
			if err == nil || got != (KueueCapacityReservationCandidate{}) {
				t.Fatalf("unadmitted capacity projected as reserved: %+v %v", got, err)
			}
			continue
		}
		if err != nil || got.ReservedBytes != f.gib<<30 || got.Source != now[i] {
			t.Fatalf("exact byte reservation for %s: %+v %v", f.name, got, err)
		}
		replayed, err := AdvanceKueueV1Beta2CapacityReservation(got, now[i], mapping, sequence)
		if err != nil || replayed != got {
			t.Fatalf("replayed capacity changed for %s: %+v %v", f.name, replayed, err)
		}
	}
	t.Log("PASS: exact byte reservation projection; replay unchanged; pending/missing is not release")
	// A busy shared queue must never enter the existing idle-queue clearance
	// path, even after the predecessor A disappears and C is readmitted.
	got, err := candidate.ReadQuotaCleared(ctx, previous[0])
	if !errors.Is(err, ErrInvalidKueueObservation) || got != (KueueV1Beta2QuotaClearedCandidate{}) {
		t.Fatalf("active queue unexpectedly yielded clearance: %+v %v", got, err)
	}
	t.Logf("PASS: %s capacity quota candidate; no placement/device proof or CCP budget release", phase)
}

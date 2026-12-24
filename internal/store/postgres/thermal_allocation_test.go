package postgres

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/operation"
)

func thermalAllocationFixture(t *testing.T) (observation.ThermalAllocationScope, WorkloadDetails) {
	t.Helper()
	p := acceptanceFixture(t, "tenant-thermal", "workload-key", "create-key", "create-event")
	s := observation.ThermalAllocationScope{TenantID: p.Workload.TenantID, ProjectID: p.Workload.ProjectID, WorkloadID: p.Workload.WorkloadID, AllocationID: p.AllocationID, ProviderID: p.ProviderID, PoolID: p.PoolID}
	d := WorkloadDetails{
		Workload: Workload{TenantID: s.TenantID, ProjectID: s.ProjectID, WorkloadID: s.WorkloadID, RequestDigest: p.Workload.RequestDigest,
			Version: 1, DesiredGeneration: 1, DesiredState: "ACTIVE", ObservedPhase: "ACCEPTED", LatestAllocationID: sql.NullString{String: s.AllocationID, Valid: true}},
		Allocations: []Allocation{{AllocationID: s.AllocationID, TenantID: s.TenantID, WorkloadID: s.WorkloadID, ProviderID: s.ProviderID, PoolID: s.PoolID, DesiredGeneration: 1, Phase: "PENDING", Version: 1}},
		Operations:  []operation.Operation{p.Operation},
	}
	return s, d
}

func TestThermalAllocationCandidateExactPendingBinding(t *testing.T) {
	s, d := thermalAllocationFixture(t)
	b, err := resolveThermalAllocation(s, d)
	if err != nil || !b.Valid() || b.Scope != s || b.Generation != d.Workload.DesiredGeneration || b.WorkloadVersion != d.Workload.Version ||
		b.AllocationVersion != d.Allocations[0].Version || b.CreateVersion != d.Operations[0].Version || b.CreateOperationID != d.Operations[0].ID ||
		b.WorkloadRequestDigest != d.Workload.RequestDigest || b.CreateRequestDigest != d.Operations[0].RequestDigest {
		t.Fatalf("incorrect binding %+v %v", b, err)
	}
	d.Workload.Version++
	d.Allocations[0].Version++
	next, err := resolveThermalAllocation(s, d)
	if err != nil || next == b || next.WorkloadVersion != 2 || next.AllocationVersion != 2 {
		t.Fatalf("lost version fence %+v %v", next, err)
	}
}

func TestThermalAllocationCandidateRejectsAmbiguousOrAdvancedState(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*observation.ThermalAllocationScope, *WorkloadDetails)
	}{
		{"truncated history", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) { d.HistoryTruncated = true }},
		{"foreign tenant", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) { s.TenantID = "other" }},
		{"foreign project", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) { s.ProjectID = "other" }},
		{"foreign workload", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) { s.WorkloadID = "other" }},
		{"foreign provider", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) { s.ProviderID = "other" }},
		{"foreign pool", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) { s.PoolID = "other" }},
		{"stale allocation", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) {
			d.Workload.LatestAllocationID.String = "other"
		}},
		{"delete requested", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) {
			d.Workload.DesiredState = "DELETE_REQUESTED"
		}},
		{"provisioning", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) {
			d.Workload.ObservedPhase = "PROVISIONING"
		}},
		{"bound", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) { d.Allocations[0].Phase = "BOUND" }},
		{"generation mismatch", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) { d.Allocations[0].DesiredGeneration++ }},
		{"duplicate current allocation", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) {
			d.Allocations = append(d.Allocations, d.Allocations[0])
			d.Allocations[1].AllocationID = "other"
		}},
		{"missing allocation", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) { d.Allocations = nil }},
		{"missing create", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) { d.Operations = nil }},
		{"competing current operation", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) {
			d.Operations = append(d.Operations, d.Operations[0])
			d.Operations[1].ID = "other"
		}},
		{"operation allocation mismatch", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) {
			d.Operations[0].AllocationID = "other"
		}},
		{"operation advanced", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) { d.Operations[0].Version++ }},
		{"operation fence", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) { d.Operations[0].FenceToken++ }},
		{"operation unknown", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) {
			d.Operations[0].Status = operation.Unknown
		}},
		{"provider resource already present", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) {
			d.Operations[0].ProviderResourceUID = "uid"
		}},
		{"cleanup required", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) {
			d.Operations[0].CleanupRequired = true
		}},
		{"invalid digest", func(s *observation.ThermalAllocationScope, d *WorkloadDetails) { d.Workload.RequestDigest = "invalid" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, d := thermalAllocationFixture(t)
			tc.change(&s, &d)
			b, err := resolveThermalAllocation(s, d)
			if !errors.Is(err, ErrUnprovenThermalAllocation) || b != (observation.ThermalAllocationBinding{}) {
				t.Fatalf("ambiguous binding %+v %v", b, err)
			}
		})
	}
}

// The regular PostgreSQL CI regression creates durable accepted rows through
// the existing transaction. No new tables, grants or dispatch behavior.
func TestReadThermalAllocationCandidatePostgres(t *testing.T) {
	db := openIntegrationDB(t)
	r, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	p := registeredAcceptanceFixture(t, r, ctx, "tenant-thermal-"+randomSuffix(t), "workload-"+randomSuffix(t), "op-"+randomSuffix(t), "event-"+randomSuffix(t))
	a, created, err := r.AcceptWorkload(ctx, p)
	if err != nil || !created {
		t.Fatalf("acceptance %t %v", created, err)
	}
	s := observation.ThermalAllocationScope{TenantID: a.Workload.TenantID, ProjectID: a.Workload.ProjectID, WorkloadID: a.Workload.WorkloadID, AllocationID: a.Allocation.AllocationID, ProviderID: a.Allocation.ProviderID, PoolID: a.Allocation.PoolID}
	want := observation.ThermalAllocationBinding{Scope: s, WorkloadRequestDigest: a.Workload.RequestDigest, CreateOperationID: a.Operation.ID, CreateRequestDigest: a.Operation.RequestDigest,
		Generation: a.Allocation.DesiredGeneration, WorkloadVersion: a.Workload.Version, AllocationVersion: a.Allocation.Version, CreateVersion: a.Operation.Version}
	if b, err := r.ReadThermalAllocationCandidate(ctx, s); err != nil || b != want {
		t.Fatalf("wrong durable binding %+v %v", b, err)
	}
	bad := s
	bad.ProjectID = "other"
	if b, err := r.ReadThermalAllocationCandidate(ctx, bad); !errors.Is(err, ErrUnprovenThermalAllocation) || b != (observation.ThermalAllocationBinding{}) {
		t.Fatalf("foreign project accepted %+v %v", b, err)
	}
	// Use the actual existing lease transition, not a synthetic row. The
	// accepted operation is already dispatchable; leasing invalidates the
	// unchanged pending CREATE candidate.
	claimed, err := r.ClaimOperation(ctx, s.TenantID, a.Operation.ID, a.Operation.Version, "thermal-test-worker", time.Minute)
	if err != nil || claimed.Status != operation.Leased {
		t.Fatalf("claim operation %+v %v", claimed, err)
	}
	if b, err := r.ReadThermalAllocationCandidate(ctx, s); !errors.Is(err, ErrUnprovenThermalAllocation) || b != (observation.ThermalAllocationBinding{}) {
		t.Fatalf("advanced operation accepted %+v %v", b, err)
	}
}

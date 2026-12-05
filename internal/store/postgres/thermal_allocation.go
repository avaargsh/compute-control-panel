package postgres

import (
	"context"
	"errors"

	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/operation"
)

var ErrUnprovenThermalAllocation = errors.New("unproven current pending Allocation for thermal assessment")

func resolveThermalAllocation(s observation.ThermalAllocationScope, d WorkloadDetails) (observation.ThermalAllocationBinding, error) {
	fail := func() (observation.ThermalAllocationBinding, error) {
		return observation.ThermalAllocationBinding{}, ErrUnprovenThermalAllocation
	}
	w := d.Workload
	if !s.Valid() || d.HistoryTruncated || w.TenantID != s.TenantID || w.ProjectID != s.ProjectID ||
		w.WorkloadID != s.WorkloadID || w.DesiredState != "ACTIVE" || w.ObservedPhase != "ACCEPTED" || w.DesiredGeneration <= 0 ||
		!w.LatestAllocationID.Valid || w.LatestAllocationID.String != s.AllocationID {
		return fail()
	}
	var a Allocation
	found := false
	for _, candidate := range d.Allocations {
		if candidate.DesiredGeneration != w.DesiredGeneration && candidate.AllocationID != s.AllocationID {
			continue
		}
		if found {
			return fail()
		}
		a, found = candidate, true
	}
	if !found || a.TenantID != s.TenantID || a.WorkloadID != s.WorkloadID || a.AllocationID != s.AllocationID ||
		a.ProviderID != s.ProviderID || a.PoolID != s.PoolID || a.DesiredGeneration != w.DesiredGeneration || a.Phase != "PENDING" {
		return fail()
	}
	var c operation.Operation
	found = false
	for _, candidate := range d.Operations {
		if candidate.Generation != uint64(w.DesiredGeneration) {
			continue
		}
		if found {
			return fail()
		}
		c, found = candidate, true
	}
	if !found || c.Validate() != nil || c.Kind != operation.Create || c.Status != operation.Pending ||
		c.TenantID != s.TenantID || c.WorkloadID != s.WorkloadID || c.AllocationID != s.AllocationID ||
		c.ProviderID != s.ProviderID || c.FenceToken != 0 || c.Version != 1 ||
		c.TargetResourceID != "" || c.TargetResourceUID != "" || c.ProviderResourceID != "" || c.ProviderResourceUID != "" ||
		c.CleanupRequired || c.ReconcileRequired || c.ErrorCode != "" || c.ManualReviewCode != "" {
		return fail()
	}
	b := observation.ThermalAllocationBinding{Scope: s, WorkloadRequestDigest: w.RequestDigest,
		CreateOperationID: c.ID, CreateRequestDigest: c.RequestDigest, Generation: w.DesiredGeneration,
		WorkloadVersion: w.Version, AllocationVersion: a.Version, CreateVersion: c.Version}
	if !b.Valid() {
		return fail()
	}
	return b, nil
}

// ReadThermalAllocationCandidate reuses the existing tenant-scoped,
// repeatable-read snapshot using the existing trusted connection/search_path.
// The caller must authorize the project/provider
// and independently obtain current signer policies and placement. This only
// pins a read-side candidate: an accepted CREATE is already dispatchable,
// so this read cannot be used as a reservation or admission gate. A future
// transaction must protect the exact binding and all shared thermal limits
// before dispatch and recheck currency under lock.
func (r *Repository) ReadThermalAllocationCandidate(ctx context.Context, s observation.ThermalAllocationScope) (observation.ThermalAllocationBinding, error) {
	if r == nil || r.db == nil || ctx == nil || ctx.Err() != nil || !s.Valid() {
		return observation.ThermalAllocationBinding{}, ErrUnprovenThermalAllocation
	}
	d, err := r.GetWorkloadDetails(ctx, s.TenantID, s.WorkloadID)
	if err != nil || ctx.Err() != nil {
		return observation.ThermalAllocationBinding{}, ErrUnprovenThermalAllocation
	}
	return resolveThermalAllocation(s, d)
}

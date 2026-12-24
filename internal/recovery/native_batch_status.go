package recovery

import (
	"context"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// ObserveWorkload is the optional native-only user read path. It cannot
// issue Job effects or update the journal; the HTTP handler authorizes and
// rechecks the request around this call.
func (d *NativeBatchDispatcher) ObserveWorkload(ctx context.Context, details postgres.WorkloadDetails) (provider.NativeWorkloadObservation, error) {
	unknown := provider.UnknownNativeWorkloadObservation()
	if d == nil || details.Workload.TenantID != d.grant.TenantID ||
		details.Workload.ProjectID != d.grant.ProjectID {
		return unknown, ErrInvalidConfiguration
	}
	state, create := nativeJournalStatus(details, d.grant.ProviderID)
	if state != "" {
		return provider.NativeWorkloadObservation{State: state, Source: "JOURNAL"}, nil
	}
	if create.ID == "" {
		return unknown, nil
	}
	h, err := d.repo.ReadNativeBatchStatus(ctx, d.grant, create, d.class)
	if err != nil {
		return unknown, err
	}
	adapter, err := d.adapter(h.Batch)
	if err != nil {
		return unknown, err
	}
	return adapter.NativeJobStatus(ctx, h.Batch.Request())
}

// Return only exact durable intent/Job object reconciliation facts. They
// cannot establish Job execution, live quota release or a released device.
// An empty state with a unique successful CREATE requests a live observation.
func nativeJournalStatus(details postgres.WorkloadDetails, providerID string) (string, operation.Operation) {
	var create, remove operation.Operation
	w := details.Workload
	if details.HistoryTruncated || !w.LatestAllocationID.Valid {
		return "", create
	}
	for _, o := range details.Operations {
		// Cross-generation DELETE intentionally has no Allocation FK;
		// its exact target UID/name and current generation bind it to
		// the successful CREATE below. Do not filter it out as an
		// unrelated Allocation operation.
		if o.Kind != operation.Delete && o.AllocationID != w.LatestAllocationID.String {
			continue
		}
		if o.TenantID != w.TenantID || o.WorkloadID != w.WorkloadID || o.ProviderID != providerID {
			return "", operation.Operation{}
		}
		switch o.Kind {
		case operation.Create:
			if create.ID != "" {
				return "", operation.Operation{}
			}
			create = o
		case operation.Delete:
			if remove.ID != "" || o.AllocationID != "" {
				return "", operation.Operation{}
			}
			remove = o
		default:
			return "", operation.Operation{}
		}
	}
	if create.ID == "" || create.Generation != 1 {
		return "", operation.Operation{}
	}
	if w.DesiredState == "DELETE_REQUESTED" {
		if w.DesiredGeneration <= 1 || remove.ID == "" || remove.Generation != uint64(w.DesiredGeneration) ||
			create.Status != operation.Succeeded || create.ProviderResourceUID == "" || create.ProviderResourceID == "" ||
			remove.TargetResourceUID != create.ProviderResourceUID || remove.TargetResourceID != create.ProviderResourceID {
			return "", operation.Operation{}
		}
		if remove.Status == operation.Succeeded {
			return "JOB_DELETION_CONFIRMED", operation.Operation{}
		}
		return "DELETE_UNCONFIRMED", operation.Operation{}
	}
	if w.DesiredState != "ACTIVE" || w.DesiredGeneration != 1 || remove.ID != "" {
		return "", operation.Operation{}
	}
	if create.Status != operation.Succeeded {
		return "CREATE_UNCONFIRMED", operation.Operation{}
	}
	if create.ProviderResourceUID == "" || create.ProviderResourceID == "" {
		return "", operation.Operation{}
	}
	return "", create
}

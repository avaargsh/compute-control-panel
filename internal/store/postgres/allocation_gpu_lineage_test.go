package postgres

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

func TestResolveAllocationGPUCreate(t *testing.T) {
	for _, name := range []string{"exact", "wrong tenant", "wrong project", "wrong provider", "wrong pool", "wrong allocation", "truncated history", "generation drift", "not active", "not bound", "missing allocation", "duplicate allocation", "missing create", "duplicate create", "other current operation", "pending create", "operation allocation mismatch", "wrong pin UID", "wrong pin fingerprint", "wrong namespace"} {
		t.Run(name, func(t *testing.T) {
			scope := AllocationGPUReadScope{TenantID: "t", ProjectID: "p", WorkloadID: "w", AllocationID: "a", ProviderID: "provider", PoolID: "pool", Namespace: "ns"}
			op := operation.Operation{ID: "create", TenantID: "t", WorkloadID: "w", AllocationID: "a", ProviderID: "provider", IdempotencyKey: "key", RequestDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Generation: 1, Version: 3, Kind: operation.Create, Status: operation.Succeeded, ProviderResourceID: "ns/job", ProviderResourceUID: "job-uid"}
			d := WorkloadDetails{Workload: Workload{TenantID: "t", ProjectID: "p", WorkloadID: "w", DesiredGeneration: 1, Version: 2, DesiredState: "ACTIVE", LatestAllocationID: sql.NullString{String: "a", Valid: true}}, Allocations: []Allocation{{AllocationID: "a", TenantID: "t", WorkloadID: "w", ProviderID: "provider", PoolID: "pool", DesiredGeneration: 1, Version: 2, Phase: "BOUND"}}, Operations: []operation.Operation{op}}
			pin := provider.KueueCreatePin{Namespace: "ns", Name: "job", UID: "job-uid", Request: provider.Request{OperationID: op.ID, TenantID: op.TenantID, WorkloadID: op.WorkloadID, ProviderID: op.ProviderID, IdempotencyKey: op.IdempotencyKey, RequestDigest: op.RequestDigest, DesiredGeneration: op.Generation, Kind: op.Kind}}
			switch name {
			case "wrong tenant":
				scope.TenantID = "other"
			case "wrong project":
				scope.ProjectID = "other"
			case "wrong provider":
				scope.ProviderID = "other"
			case "wrong pool":
				scope.PoolID = "other"
			case "wrong allocation":
				scope.AllocationID = "other"
			case "truncated history":
				d.HistoryTruncated = true
			case "generation drift":
				d.Workload.DesiredGeneration++
			case "not active":
				d.Workload.DesiredState = "DELETE_REQUESTED"
			case "not bound":
				d.Allocations[0].Phase = "RELEASING"
			case "missing allocation":
				d.Allocations = nil
			case "duplicate allocation":
				d.Allocations = append(d.Allocations, d.Allocations[0])
			case "missing create":
				d.Operations = nil
			case "duplicate create":
				d.Operations = append(d.Operations, op)
			case "other current operation":
				other := op
				other.ID = "update"
				other.Kind = operation.Update
				d.Operations = append(d.Operations, other)
			case "pending create":
				d.Operations[0].Status = operation.Pending
			case "operation allocation mismatch":
				d.Operations[0].AllocationID = "other"
			case "wrong pin UID":
				pin.UID = "successor"
			case "wrong pin fingerprint":
				pin.Request.IdempotencyKey = "other"
			case "wrong namespace":
				scope.Namespace = "other"
			}
			got, err := resolveAllocationGPUCreate(scope, d)
			if err == nil {
				err = validateAllocationGPUCreatePin(scope, got, pin)
			}
			if (err == nil) != (name == "exact") {
				t.Fatalf("got=%+v err=%v", got, err)
			}
			if name == "exact" && (got.AllocationVersion != 2 || got.CreateVersion != 3 || got.JobUID != "job-uid") {
				t.Fatalf("wrong lineage %+v", got)
			}
		})
	}
}

func TestCollectAllocationScheduledPluginInputsFence(t *testing.T) {
	for _, name := range []string{"exact", "wrong scope", "wrong job", "wrong namespace", "before denied", "after denied", "collection denied", "version drift", "allocation drift", "cancelled", "invalid window"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := AllocationGPUReadScope{Namespace: "ns"}
			q := provider.DRAMultiSliceQuery{Devices: provider.DRADeviceSetQuery{Pod: provider.DRAPodClaimQuery{Claim: provider.DRAClaimQuery{Namespace: "ns"}, ExpectedJobUID: "job-uid"}}}
			l := AllocationGPUCreateLineage{Scope: s, JobUID: "job-uid", AllocationVersion: 2, CreateVersion: 3}
			if name == "wrong job" {
				q.Devices.Pod.ExpectedJobUID = "other"
			}
			if name == "wrong namespace" {
				q.Devices.Pod.Claim.Namespace = "other"
			}
			if name == "wrong scope" {
				l.Scope.Namespace = "other"
			}
			reads, collects := 0, 0
			read := func(context.Context) (AllocationGPUCreateLineage, error) {
				reads++
				v := l
				if (name == "before denied" && reads == 1) || (name == "after denied" && reads == 2) {
					return v, errors.New("denied")
				}
				if reads == 2 {
					if name == "version drift" {
						v.CreateVersion++
					}
					if name == "allocation drift" {
						v.AllocationVersion++
					}
					if name == "cancelled" {
						cancel()
					}
				}
				return v, nil
			}
			input := provider.ScheduledPluginInputs{ScheduledObservedAt: time.Now()}
			collect := func(context.Context) (provider.ScheduledPluginInputs, error) {
				collects++
				if name == "collection denied" {
					return input, errors.New("denied")
				}
				return input, nil
			}
			window := time.Second
			if name == "invalid window" {
				window = time.Minute
			}
			got, err := collectAllocationScheduledPluginInputs(ctx, s, q, window, read, collect)
			if name == "exact" {
				if err != nil || reads != 2 || collects != 1 || !reflect.DeepEqual(got.Inputs, input) || got.Lineage != l {
					t.Fatalf("got=%+v err=%v", got, err)
				}
				return
			}
			if err == nil || !reflect.DeepEqual(got, AllocationScheduledPluginInputs{}) {
				t.Fatalf("accepted invalid result %+v %v", got, err)
			}
			if (name == "wrong scope" || name == "wrong job" || name == "wrong namespace" || name == "before denied" || name == "invalid window") && collects != 0 {
				t.Fatal("unexpected collection before validation")
			}
		})
	}
}

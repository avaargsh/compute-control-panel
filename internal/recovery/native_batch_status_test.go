package recovery

import (
	"database/sql"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

func TestNativeJournalStatusDoesNotImplyResourceRelease(t *testing.T) {
	for _, tt := range []struct {
		name    string
		change  func(*postgres.WorkloadDetails)
		state   string
		collect bool
	}{
		{"successful create is live read", func(*postgres.WorkloadDetails) {}, "", true},
		{"pending create", func(d *postgres.WorkloadDetails) { d.Operations[0].Status = operation.Pending }, "CREATE_UNCONFIRMED", false},
		{"unknown create", func(d *postgres.WorkloadDetails) { d.Operations[0].Status = operation.Unknown }, "CREATE_UNCONFIRMED", false},
		{"truncated", func(d *postgres.WorkloadDetails) { d.HistoryTruncated = true }, "", false},
		{"wrong provider", func(d *postgres.WorkloadDetails) { d.Operations[0].ProviderID = "wrong" }, "", false},
		{"create without UID", func(d *postgres.WorkloadDetails) { d.Operations[0].ProviderResourceUID = "" }, "", false},
		{"delete pending", func(d *postgres.WorkloadDetails) { setDelete(d, operation.Pending) }, "DELETE_UNCONFIRMED", false},
		{"delete succeeded", func(d *postgres.WorkloadDetails) { setDelete(d, operation.Succeeded) }, "JOB_DELETION_CONFIRMED", false},
		{"delete wrong UID", func(d *postgres.WorkloadDetails) {
			setDelete(d, operation.Succeeded)
			d.Operations[1].TargetResourceUID = "wrong"
		}, "", false},
		{"cross-generation delete with unexpected allocation", func(d *postgres.WorkloadDetails) {
			setDelete(d, operation.Succeeded)
			d.Operations[1].AllocationID = "alloc"
		}, "", false},
		{"delete wrong generation", func(d *postgres.WorkloadDetails) { setDelete(d, operation.Succeeded); d.Operations[1].Generation = 3 }, "", false},
		{"duplicate create", func(d *postgres.WorkloadDetails) { d.Operations = append(d.Operations, d.Operations[0]) }, "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := postgres.WorkloadDetails{Workload: postgres.Workload{TenantID: "tenant", WorkloadID: "w", DesiredState: "ACTIVE", DesiredGeneration: 1, LatestAllocationID: sql.NullString{String: "alloc", Valid: true}}, Operations: []operation.Operation{{ID: "create", TenantID: "tenant", WorkloadID: "w", AllocationID: "alloc", ProviderID: "p", Generation: 1, Kind: operation.Create, Status: operation.Succeeded, ProviderResourceUID: "uid", ProviderResourceID: "ns/job"}}}
			tt.change(&d)
			got, op := nativeJournalStatus(d, "p")
			if got != tt.state || (op.ID != "") != tt.collect {
				t.Fatalf("got %q/%q want %q/%t", got, op.ID, tt.state, tt.collect)
			}
		})
	}
}

func setDelete(d *postgres.WorkloadDetails, status operation.Status) {
	d.Workload.DesiredState = "DELETE_REQUESTED"
	d.Workload.DesiredGeneration = 2
	d.Operations = append(d.Operations, operation.Operation{ID: "delete", TenantID: "tenant", WorkloadID: "w", AllocationID: "", ProviderID: "p", Generation: 2, Kind: operation.Delete, Status: status, TargetResourceUID: "uid", TargetResourceID: "ns/job"})
}

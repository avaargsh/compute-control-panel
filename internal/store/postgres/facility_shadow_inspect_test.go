package postgres

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/operation"
)

func TestFacilityShadowInspectInvalid(t *testing.T) {
	var r *Repository
	if got, err := r.InspectFacilityShadowHold(t.Context(), observation.ThermalAllocationScope{}, "facility"); !errors.Is(err, ErrFacilityShadowInspectUnproven) || !reflect.DeepEqual(got, FacilityShadowHoldStatus{}) {
		t.Fatalf("nil repository: %+v %v", got, err)
	}
	if got, err := inspectFacilityShadowHold(t.Context(), nil, observation.ThermalAllocationScope{}, "facility"); !errors.Is(err, ErrFacilityShadowInspectUnproven) || !reflect.DeepEqual(got, FacilityShadowHoldStatus{}) {
		t.Fatalf("nil query: %+v %v", got, err)
	}
}

func assertFacilityShadowRead(t *testing.T, ctx context.Context, r *Repository, facility string, v observation.VerifiedFacilityAssessment, expired, changed bool, status operation.Status) FacilityShadowHoldStatus {
	t.Helper()
	got, err := r.InspectFacilityShadowHold(ctx, v.Allocation().Scope, facility)
	a := v.Assessment()
	if err != nil || !got.Cooling.Held || got.Cooling.EvidenceExpired != expired || got.LifecycleChanged != changed || got.Cooling.CreateStatus != status ||
		got.HistoricalBinding != v.Allocation() || got.Digests != v.Digests() || got.PowerBudgetRevision != a.Power.BudgetRevision ||
		!reflect.DeepEqual(got.PowerHostCharges, a.Power.HostCharges) || !reflect.DeepEqual(got.Cooling.HostCharges, a.Cooling.HostCharges) ||
		len(got.PowerCharges) != len(a.Power.Constraints) || len(got.CoolingCharges) != len(a.Cooling.Constraints) {
		t.Fatalf("joint historical read %+v %v", got, err)
	}
	for i, c := range a.Power.Constraints {
		if got.PowerCharges[i] != (FacilityPowerHeldCharge{Scope: c.Scope, Watts: c.DemandWatts}) {
			t.Fatalf("power charge mismatch %+v %+v", got.PowerCharges[i], c)
		}
	}
	for i, c := range a.Cooling.Constraints {
		if got.CoolingCharges[i] != (FacilityCoolingHeldCharge{Scope: c.Scope, Watts: c.DemandWatts}) {
			t.Fatalf("cooling charge mismatch %+v %+v", got.CoolingCharges[i], c)
		}
	}
	return got
}

// The real isolated PG fixture deliberately corrupts history inside rolled
// back owner transactions. This proves fail-closed decoding/aggregation even
// if a privileged owner bypasses append-only guards. No actual hold changes.
func checkFacilityShadowInspectFaults(t *testing.T, ctx context.Context, db *sql.DB, r *Repository, facility string, v observation.VerifiedFacilityAssessment) {
	t.Helper()
	s := v.Allocation().Scope
	for _, field := range []string{"tenant", "project", "workload", "allocation", "provider", "pool", "facility"} {
		bad, f := s, facility
		switch field {
		case "tenant":
			bad.TenantID = "foreign"
		case "project":
			bad.ProjectID = "foreign"
		case "workload":
			bad.WorkloadID = "foreign"
		case "allocation":
			bad.AllocationID = "foreign"
		case "provider":
			bad.ProviderID = "foreign"
		case "pool":
			bad.PoolID = "foreign"
		case "facility":
			f = "foreign"
		}
		if got, err := r.InspectFacilityShadowHold(ctx, bad, f); !errors.Is(err, ErrFacilityShadowInspectUnproven) || !reflect.DeepEqual(got, FacilityShadowHoldStatus{}) {
			t.Fatalf("foreign %s: %+v %v", field, got, err)
		}
	}
	for _, fault := range []struct{ table, sql string }{
		{"power_charges", `UPDATE ccp_thermal_shadow_candidate.power_charges SET watts=watts+1 WHERE allocation_id=$1 AND scope_kind='facility'`},
		{"power_charges", `DELETE FROM ccp_thermal_shadow_candidate.power_charges WHERE allocation_id=$1 AND scope_kind='rack'`},
		{"charges", `UPDATE ccp_thermal_shadow_candidate.charges SET watts=watts+1 WHERE allocation_id=$1 AND scope_kind='facility'`},
		{"joint_evidence", `UPDATE ccp_thermal_shadow_candidate.joint_evidence SET power_host_charges=jsonb_set(power_host_charges,'{0,Watts}','1'::jsonb) WHERE allocation_id=$1`},
		{"reservations", `UPDATE ccp_thermal_shadow_candidate.reservations SET workload_version=workload_version+1 WHERE allocation_id=$1`},
	} {
		func() {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			// table is from the fixed local fixture list, never user input.
			if _, err := tx.ExecContext(ctx, "ALTER TABLE ccp_thermal_shadow_candidate."+fault.table+" DISABLE TRIGGER thermal_history_no_rewrite"); err != nil {
				t.Fatal(err)
			}
			wrote, err := tx.ExecContext(ctx, fault.sql, s.AllocationID)
			if err != nil {
				t.Fatal(err)
			}
			n, err := wrote.RowsAffected()
			if err != nil || n != 1 {
				t.Fatalf("fault injection rows=%d err=%v", n, err)
			}
			if got, err := inspectFacilityShadowHold(ctx, tx, s, facility); !errors.Is(err, ErrFacilityShadowInspectUnproven) || !reflect.DeepEqual(got, FacilityShadowHoldStatus{}) {
				t.Fatalf("corrupt %s accepted %+v %v", fault.table, got, err)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
		}()
	}
	// A historical hold may no longer be the workload's latest allocation.
	// Simulate an authoritative version/generation advancement in a rollback
	// fixture, without creating another reservation or refunding the old one.
	func() {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `UPDATE public.compute_workloads SET desired_generation=desired_generation+1,
			version=version+1,latest_allocation_id=NULL,desired_state='DELETE_REQUESTED'
			WHERE tenant_id=$1 AND workload_id=$2`, s.TenantID, s.WorkloadID); err != nil {
			t.Fatal(err)
		}
		got, err := inspectFacilityShadowHold(ctx, tx, s, facility)
		if err != nil || !got.Cooling.Held || !got.LifecycleChanged || got.StillLatestAllocation ||
			got.CurrentWorkloadGeneration != v.Allocation().Generation+1 || got.HistoricalBinding != v.Allocation() {
			t.Fatalf("advanced workload with retained historical hold: %+v %v", got, err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
	}()
	assertFacilityShadowRead(t, ctx, r, facility, v, false, false, operation.Pending)
}

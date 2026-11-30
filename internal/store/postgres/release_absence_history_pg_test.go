package postgres

import (
	"errors"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

func TestReadDurableDeleteAbsence(t *testing.T) {
	repo, db, ctx, current := setupReconciliationForKind(t, operation.Delete)
	if _, _, err := repo.ReadDurableDeleteAbsence(ctx, current.TenantID, current.ID); !errors.Is(err, operation.ErrObservation) {
		t.Fatalf("unfinished DELETE returned absence: %v", err)
	}
	obs := trustedObservation(current, operation.TargetAbsent)
	obs.TargetResourceID = current.TargetResourceID
	obs.TargetResourceUID = current.TargetResourceUID
	evidence := inspectionEvidence(current, obs)
	finished, err := repo.ReconcileOperation(ctx, current.TenantID, current.ID, current.Version,
		"reconciler", current.FenceToken, evidence)
	if err != nil || finished.Status != operation.Succeeded {
		t.Fatalf("reconcile: %+v err=%v", finished, err)
	}

	restarted, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	got, recorded, err := restarted.ReadDurableDeleteAbsence(ctx, current.TenantID, current.ID)
	if err != nil || got.ID != finished.ID || got.Version != finished.Version ||
		recorded.ObservationID != evidence.ObservationID || recorded.EventID != evidence.EventID ||
		recorded.Source != evidence.Source || recorded.AdapterVersion != evidence.AdapterVersion ||
		recorded.Observation.TargetResourceUID != current.TargetResourceUID ||
		!recorded.Observation.ObservedAt.Equal(obs.ObservedAt) {
		t.Fatalf("durable absence read: operation=%+v evidence=%+v err=%v", got, recorded, err)
	}
	if _, _, err := restarted.ReadDurableDeleteAbsence(ctx, "foreign-tenant", current.ID); err == nil {
		t.Fatal("foreign tenant read historical absence")
	}
	if _, _, err := restarted.ReadDurableDeleteAbsence(ctx, " "+current.TenantID, current.ID); err == nil {
		t.Fatal("malformed tenant read historical absence")
	}
}

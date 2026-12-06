package postgres

import (
	"context"
	"database/sql"
	"reflect"
	"sort"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// ThermalShadowDevicePreflight contains one device assertion and its existing
// correlation inputs. All sources must be independently registered. A batch
// is bounded to the immutable historical Claim's exact device set.
type ThermalShadowDevicePreflight struct {
	Verifier  *provider.DRAUnprepareVerifier
	Candidate provider.ReleaseEvidenceCandidate
	Signed    provider.SignedDRAUnprepare
}

func thermalOperationRequest(o operation.Operation) provider.Request {
	return provider.Request{OperationID: o.ID, TenantID: o.TenantID, WorkloadID: o.WorkloadID,
		ProviderID: o.ProviderID, IdempotencyKey: o.IdempotencyKey, RequestDigest: o.RequestDigest,
		DesiredGeneration: o.Generation, Kind: o.Kind, TargetResourceID: o.TargetResourceID, TargetResourceUID: o.TargetResourceUID}
}

// sameThermalClaimObservations requires one coherent structural claim/queue
// observation across the device receipts; only the selected device differs.
func sameThermalClaimObservations(a, b provider.ReleaseEvidenceCandidate) bool {
	a.PriorPodClaim.Claim.Device, b.PriorPodClaim.Claim.Device = provider.DRAAllocatedDevice{}, provider.DRAAllocatedDevice{}
	a.ClaimUnallocated.PreviousDevice, b.ClaimUnallocated.PreviousDevice = provider.DRAAllocatedDevice{}, provider.DRAAllocatedDevice{}
	return a.PriorQueue == b.PriorQueue && a.PodAbsent == b.PodAbsent && a.QuotaCleared == b.QuotaCleared &&
		a.PriorPodClaim == b.PriorPodClaim && a.ClaimUnallocated == b.ClaimUnallocated &&
		reflect.DeepEqual(a.ClaimAbsent, b.ClaimAbsent)
}

// exactThermalClaimCoverage rejects counts that hide duplicate, extra or
// foreign devices and receipt epochs. The caller must load the pin from the
// existing immutable binding store, not from these candidate inputs.
func exactThermalClaimCoverage(pin provider.KueuePreDeleteDRASnapshot, batch []ThermalShadowDevicePreflight) bool {
	if pin.Digest == "" || len(pin.Devices) == 0 || len(pin.Devices) > 128 || len(batch) != len(pin.Devices) {
		return false
	}
	want := make(map[provider.DRAAllocatedDevice]bool, len(pin.Devices))
	for _, d := range pin.Devices {
		if want[d] {
			return false
		}
		want[d] = true
	}
	cluster := batch[0].Signed.Event.ClusterID
	if cluster == "" {
		return false
	}
	for _, p := range batch {
		e := p.Signed.Event
		c := p.Candidate
		if p.Verifier == nil || c.PreDeleteSnapshot == nil || c.PreDeleteSnapshot.Digest != pin.Digest ||
			c.Create.ID != pin.CreateOperationID || c.Delete.ID != pin.DeleteOperationID ||
			e.ClusterID != cluster || e.ClaimNamespace != pin.Namespace || e.ClaimName != pin.Claim.Name ||
			e.ClaimUID != pin.Claim.UID || e.AllocatedClaimResourceVersion != pin.Claim.ResourceVersion ||
			e.PodUID != pin.Pod.UID || e.NodeName != pin.NodeName || !want[e.AllocatedDevice] ||
			!sameThermalClaimObservations(batch[0].Candidate, c) {
			return false
		}
		delete(want, e.AllocatedDevice)
	}
	return len(want) == 0
}

// RecordThermalShadowClaimCoverage validates and journals exactly one receipt
// per device in the independently persisted pre-DELETE Claim snapshot, in one
// transaction. Returns the number of newly appended per-device preflights;
// an exact, still-current replay returns zero. On any failure the entire new
// batch rolls back. Previously committed per-device history is untouched.
// Caller must independently authorize scope. This supports only a single
// historical Claim; no whole-Allocation or physical release is inferred,
// no capacity is returned, and it never mutates lifecycle rows.
func (r *Repository) RecordThermalShadowClaimCoverage(ctx context.Context, s observation.ThermalAllocationScope, facilityID string, batch []ThermalShadowDevicePreflight) (int, error) {
	if r == nil || r.db == nil || ctx == nil || ctx.Err() != nil || !s.Valid() || facilityID == "" || len(batch) == 0 || len(batch) > 128 {
		return 0, ErrThermalShadowReleaseUnproven
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n, err := recordThermalShadowClaimCoverageTx(ctx, tx, s, facilityID, batch)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

func recordThermalShadowClaimCoverageTx(ctx context.Context, tx *sql.Tx, s observation.ThermalAllocationScope, facilityID string, batch []ThermalShadowDevicePreflight) (int, error) {
	if ctx == nil || tx == nil || !s.Valid() || facilityID == "" || len(batch) == 0 || len(batch) > 128 {
		return 0, ErrThermalShadowReleaseUnproven
	}
	first := batch[0].Candidate
	if first.PreDeleteSnapshot == nil || first.Create.TenantID != s.TenantID || first.Create.WorkloadID != s.WorkloadID ||
		first.Create.ProviderID != s.ProviderID || first.Create.AllocationID != s.AllocationID {
		return 0, ErrThermalShadowReleaseUnproven
	}
	// The durable snapshot is immutable. Subsequent preflights independently
	// verify the operation/absence rows, source keys, signatures and fence.
	pin, err := provider.ReadPinnedPreDeleteDRASnapshotSameTx(ctx, tx, first.PreDeleteSnapshot.Namespace,
		thermalOperationRequest(first.Create), thermalOperationRequest(first.Delete))
	if err != nil || !exactThermalClaimCoverage(pin, batch) {
		return 0, ErrThermalShadowReleaseUnproven
	}
	// Acquire any distinct source-key locks in deterministic order. The
	// existing per-device writer takes the facility lock first; it and each
	// subsequent row/source lock are retained until the batch commits.
	ordered := append([]ThermalShadowDevicePreflight(nil), batch...)
	sort.Slice(ordered, func(i, j int) bool {
		a, b := ordered[i].Signed.Event, ordered[j].Signed.Event
		if a.SourceID != b.SourceID {
			return a.SourceID < b.SourceID
		}
		if a.KeyID != b.KeyID {
			return a.KeyID < b.KeyID
		}
		return a.EventID < b.EventID
	})
	n := 0
	for _, p := range ordered {
		// Do not reinterpret a historical preflight under a different
		// operation or provider absence from the batch's first candidate.
		if p.Candidate.Create != first.Create || p.Candidate.Delete != first.Delete ||
			!sameThermalAbsence(p.Candidate.ProviderAbsence, first.ProviderAbsence) {
			return 0, ErrThermalShadowReleaseUnproven
		}
		fresh, err := recordThermalShadowReleaseTx(ctx, tx, s, facilityID, p.Verifier, p.Candidate, p.Signed)
		if err != nil {
			return 0, err
		}
		if fresh {
			n++
		}
	}
	// Recheck every source/event after all locks and writes, not only the
	// last event. An earlier event may have expired while collecting locks.
	for _, p := range ordered {
		var now time.Time
		if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
			return 0, err
		}
		if err := provider.RequireRecordedDRAUnprepareReceipt(ctx, tx, p.Verifier, p.Candidate, p.Signed, now); err != nil {
			return 0, err
		}
	}
	return n, nil
}

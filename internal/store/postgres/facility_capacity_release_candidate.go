package postgres

import (
	"context"
	"database/sql"
	"errors"
	"slices"
)

// releaseFacilityCandidate consumes the persisted result of the existing DRA
// release authority; it never establishes physical absence or updates source
// projections. The ID is a lookup key, not caller-supplied evidence. Only the
// isolated administrative candidate database may execute this unmounted path.
// A successor before first consumption is deliberately fenced (capacity stays
// charged). Exact historical replay of a stored receipt is non-actuating.
func (r *Repository) releaseFacilityCandidate(ctx context.Context, p facilityReserveRequest, eventID string) (bool, error) {
	demands, err := canonicalFacilityDemands(p)
	if err != nil || !validSHA256Digest(eventID) {
		return false, errFacilityFence
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	// Reuse the canonical scope and lock order. The event is the DRA
	// authority's durable result, not a second CREATE/DELETE operation writer.
	scope, err := lockFacilityAllocation(ctx, tx, p)
	if err != nil {
		return false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT domain_id,kind,domain_revision,watts,state,create_operation_id,release_event_id,release_evidence_digest
		FROM public.compute_facility_capacity_reservations WHERE allocation_id=$1 AND tenant_id=$2`, p.AllocationID, p.TenantID)
	if err != nil {
		return false, err
	}
	var existing []facilityDemand
	var existingState, boundCreate, releaseDigest string
	for rows.Next() {
		var d facilityDemand
		var state, createID string
		var event, digest sql.NullString
		if err := rows.Scan(&d.Domain.ID, &d.Domain.Kind, &d.Revision, &d.Watts, &state, &createID, &event, &digest); err != nil {
			rows.Close()
			return false, err
		}
		if (state != "RESERVED" && state != "COMMITTED" && state != "RELEASED") ||
			(existingState != "" && (existingState != state || boundCreate != createID)) ||
			(state == "RELEASED" && (!event.Valid || event.String != eventID ||
				!digest.Valid || !validSHA256Digest(digest.String) || (releaseDigest != "" && releaseDigest != digest.String))) {
			rows.Close()
			return false, errFacilityFence
		}
		existingState, boundCreate = state, createID
		releaseDigest = digest.String
		existing = append(existing, d)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false, err
	}
	if len(existing) == 0 {
		return false, errFacilityFence
	}
	replay := p
	replay.Demands = existing
	sorted, err := canonicalFacilityDemands(replay)
	if err != nil || !slices.Equal(sorted, demands) {
		return false, ErrIdempotencyConflict
	}
	if existingState == "RELEASED" {
		return false, tx.Commit()
	}
	if scope.state != "DELETE_REQUESTED" || scope.workloadPhase != "RELEASED" || scope.phase != "RELEASED" ||
		scope.generation <= p.Generation || scope.observedGeneration != scope.generation || !scope.latest.Valid || scope.latest.String != p.AllocationID {
		return false, errFacilityFence
	}

	// Validate the durable event against the exact locked terminal projections,
	// NOT the Outbox dispatch state or any external receipt. DRA's writer owns
	// evidence correlation; we do not duplicate its verification authority.
	err = tx.QueryRowContext(ctx, `SELECT payload->>'evidence_digest' FROM public.compute_outbox_events
		WHERE event_id=$1 AND tenant_id=$2 AND aggregate_id=$3
		AND producer='compute-control-panel' AND aggregate_type='compute_allocation'
		AND event_type='compute.allocation.released.v1' AND schema_version=1
		AND causation_id IS NOT NULL AND causation_id<>'' AND correlation_id<>''
		AND payload @> jsonb_build_object('workload_id',$4::text,'allocation_id',$3::text,'provider_id',$5::text,
			'allocation_generation',$6::bigint,'desired_generation',$7::bigint,'allocation_version',$8::bigint,
			'workload_version',$9::bigint,'phase','RELEASED','create_operation_id',$10::text)
		AND payload->>'evidence_digest' ~ '^sha256:[a-f0-9]{64}$'
		AND payload->>'driver_payload_digest' ~ '^sha256:[a-f0-9]{64}$'
		AND payload->>'predelete_snapshot_digest' ~ '^sha256:[a-f0-9]{64}$'
		AND jsonb_typeof(payload->'delete_operation_id')='string' AND payload->>'delete_operation_id'<>''
		AND jsonb_typeof(payload->'driver_event_id')='string' AND payload->>'driver_event_id'<>'' FOR SHARE`,
		eventID, p.TenantID, p.AllocationID, p.WorkloadID, p.ProviderID, p.Generation,
		scope.generation, scope.allocationVersion, scope.workloadVersion, boundCreate).Scan(&releaseDigest)
	if errors.Is(err, sql.ErrNoRows) {
		return false, errFacilityFence
	}
	if err != nil {
		return false, err
	}

	// Source expiry or changed domain revision cannot manufacture a release,
	// and does not block consuming a proven terminal result. Reuse still
	// requires a fresh, valid budget, checked separately by reserve/commit.
	for _, d := range demands {
		if _, err := lockFacilityDomain(ctx, tx, d); err != nil {
			return false, err
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE public.compute_facility_capacity_reservations
		SET state='RELEASED',released_at=statement_timestamp(),release_event_id=$3,release_evidence_digest=$4
		WHERE allocation_id=$1 AND tenant_id=$2 AND state=$5`,
		p.AllocationID, p.TenantID, eventID, releaseDigest, existingState)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected != int64(len(demands)) {
		return false, errFacilityFence
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

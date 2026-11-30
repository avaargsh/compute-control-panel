package postgres

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

// ReadDurableDeleteAbsence reads evidence committed by ReconcileOperation,
// never synthesizes absence from a successful DELETE status. The caller
// supplies authenticated tenant scope. This read-only snapshot is historical
// evidence, not collector attestation, physical release, or commit authority.
func (r *Repository) ReadDurableDeleteAbsence(ctx context.Context, tenantID, operationID string) (operation.Operation, InspectionEvidence, error) {
	var zero operation.Operation
	var empty InspectionEvidence
	if r == nil || r.db == nil || ctx == nil {
		return zero, empty, operation.ErrInvalid
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return zero, empty, err
	}
	defer tx.Rollback()
	o, e, err := readDurableDeleteAbsenceTx(ctx, tx, tenantID, operationID)
	if err != nil {
		return zero, empty, err
	}
	if err := tx.Commit(); err != nil {
		return zero, empty, err
	}
	return o, e, nil
}

func readDurableDeleteAbsenceTx(ctx context.Context, tx *sql.Tx, tenantID, operationID string) (operation.Operation, InspectionEvidence, error) {
	var zero operation.Operation
	var empty InspectionEvidence
	for _, v := range []string{tenantID, operationID} {
		if v == "" || strings.TrimSpace(v) != v || strings.ContainsRune(v, 0) {
			return zero, empty, operation.ErrInvalid
		}
	}
	o, err := scanOperation(tx.QueryRowContext(ctx,
		"SELECT "+operationColumns+" FROM public.compute_operations WHERE tenant_id=$1 AND compute_operation_id=$2",
		tenantID, operationID))
	if err != nil {
		return zero, empty, err
	}
	if o.Kind != operation.Delete || o.Status != operation.Succeeded {
		return zero, empty, operation.ErrObservation
	}
	const query = `SELECT b.observation_id, e.event_id, e.correlation_id,
		b.source, b.adapter_version, b.provider_resource_version,
		b.observed_at, b.source_timestamp, b.response_digest, b.details
	FROM public.compute_resource_observations b
	JOIN public.compute_outbox_events e ON e.tenant_id=b.tenant_id
		AND e.aggregate_id=b.compute_operation_id AND e.causation_id=b.observation_id
	WHERE b.tenant_id=$1 AND b.compute_operation_id=$2
		AND b.workload_id=$3 AND b.provider_id=$4 AND b.desired_generation=$5
		AND b.resource_kind='provider.operation' AND b.result='UNKNOWN'
		AND b.operation_result='TARGET_ABSENT'
		AND b.provider_resource_id IS NULL AND b.provider_resource_uid IS NULL
		AND e.producer=$6 AND e.aggregate_type='compute_operation'
		AND e.event_type='compute.operation.reconciled.v1'
		AND e.payload->>'operation_version'=$7 AND e.payload->>'status'='SUCCEEDED'
		AND e.payload->>'observation_id'=b.observation_id
		AND e.payload->>'operation_id'=b.compute_operation_id
		AND e.payload->>'workload_id'=b.workload_id
		AND e.payload->>'desired_generation'=$8
	LIMIT 2`
	rows, err := tx.QueryContext(ctx, query, tenantID, operationID, o.WorkloadID, o.ProviderID,
		o.Generation, producerName, strconv.FormatUint(o.Version, 10), strconv.FormatUint(o.Generation, 10))
	if err != nil {
		return zero, empty, err
	}
	defer rows.Close()
	var e InspectionEvidence
	var found bool
	for rows.Next() {
		if found {
			return zero, empty, operation.ErrObservation
		}
		found = true
		var rv, digest string
		var observedAt, sourceTimestamp time.Time
		var raw []byte
		if err := rows.Scan(&e.ObservationID, &e.EventID, &e.CorrelationID,
			&e.Source, &e.AdapterVersion, &rv, &observedAt, &sourceTimestamp, &digest, &raw); err != nil {
			return zero, empty, err
		}
		if err := json.Unmarshal(raw, &e.Observation); err != nil {
			return zero, empty, fmt.Errorf("decode durable observation: %w", err)
		}
		canonical, err := json.Marshal(e.Observation)
		if err != nil {
			return zero, empty, err
		}
		hash := sha256.Sum256(canonical)
		b := e.Observation
		if e.validate() != nil || digest != "sha256:"+hex.EncodeToString(hash[:]) ||
			b.OperationID != o.ID || b.TenantID != o.TenantID || b.WorkloadID != o.WorkloadID ||
			b.ProviderID != o.ProviderID || b.DesiredGeneration != o.Generation ||
			b.Result != operation.TargetAbsent || b.TargetResourceID != o.TargetResourceID ||
			b.TargetResourceUID != o.TargetResourceUID || b.ResourceID != "" || b.ResourceUID != "" ||
			b.ResourceOperationID != "" || b.ResourceGeneration != 0 || b.ErrorCode != "" || b.ReasonCode != "" ||
			b.ResourceVersion != rv || strings.TrimSpace(rv) != rv || rv == "" || strings.ContainsRune(rv, 0) ||
			b.ObservedAt.IsZero() || !observedAt.Equal(sourceTimestamp) ||
			b.ObservedAt.Sub(observedAt) <= -time.Microsecond || b.ObservedAt.Sub(observedAt) >= time.Microsecond {
			return zero, empty, operation.ErrObservation
		}
	}
	if err := rows.Err(); err != nil {
		return zero, empty, err
	}
	if !found {
		return zero, empty, operation.ErrObservation
	}
	if err := rows.Close(); err != nil {
		return zero, empty, err
	}
	return o, e, nil
}

package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// ErrKueueCapacityEvidenceFence is a failed structural/transactional check,
// not proof that the underlying Kueue reservation or device is gone.
var ErrKueueCapacityEvidenceFence = errors.New("Kueue capacity evidence fence rejected")

const maxCapacityEvidenceBytes = 262144

// lockedCapacityPin carries the exact immutable row read under the current
// transaction. It is not a new binding store or a caller-supplied identity.
type lockedCapacityPin struct{ pin provider.KueueCreatePin }

func (p lockedCapacityPin) GetCreatePinContext(ctx context.Context, namespace string, req provider.Request) (provider.KueueCreatePin, bool, error) {
	if err := ctx.Err(); err != nil {
		return provider.KueueCreatePin{}, false, err
	}
	return p.pin, p.pin.Namespace == namespace && p.pin.Request == req, nil
}

// Lock the current Allocation's entire CREATE lineage before reading the
// candidate row, including the immutable pin. A superseded generation, an
// unknown CREATE, a DELETE intent or an unproved UID cannot open or advance
// this evidence. No caller-controlled row versions or RVs act as authority.
func lockKueueCapacityPin(ctx context.Context, tx *sql.Tx, namespace, allocationID string, req provider.Request) (lockedCapacityPin, error) {
	var p provider.KueueCreatePin
	var gen int64
	err := tx.QueryRowContext(ctx, `
		SELECT p.namespace, p.job_name, p.job_uid, p.tenant_id, p.operation_id,
		       p.workload_id, p.provider_id, p.idempotency_key, p.request_digest,
		       p.desired_generation, p.operation_kind, p.target_resource_id, p.target_resource_uid
		FROM public.compute_workloads w
		JOIN public.compute_allocations a ON a.tenant_id=w.tenant_id AND a.workload_id=w.workload_id
		  AND a.allocation_id=w.latest_allocation_id AND a.allocation_id=$3
		  AND a.desired_generation=w.desired_generation
		JOIN public.compute_operations c ON c.tenant_id=w.tenant_id AND c.workload_id=w.workload_id
		  AND c.allocation_id=a.allocation_id AND c.provider_id=a.provider_id
		  AND c.desired_generation=a.desired_generation AND c.compute_operation_id=$4
		JOIN public.kueue_job_create_pins p ON p.tenant_id=c.tenant_id AND p.operation_id=c.compute_operation_id
		  AND p.namespace=$5 AND p.workload_id=c.workload_id AND p.provider_id=c.provider_id
		  AND p.desired_generation=c.desired_generation AND p.request_digest=c.provider_request_digest
		  AND p.idempotency_key=c.idempotency_key
		  AND c.provider_resource_id=p.namespace || '/' || p.job_name AND c.provider_resource_uid=p.job_uid
		WHERE w.tenant_id=$1 AND w.workload_id=$2 AND w.desired_state='ACTIVE'
		  AND w.observed_phase IN ('ACCEPTED','PROVISIONING','ALLOCATED')
		  AND a.phase IN ('PENDING','BOUND')
		  AND c.operation_kind='CREATE' AND c.status='SUCCEEDED' AND p.operation_kind='CREATE'
		FOR UPDATE OF w,a,c,p
	`, req.TenantID, req.WorkloadID, allocationID, req.OperationID, namespace).Scan(
		&p.Namespace, &p.Name, &p.UID, &p.Request.TenantID, &p.Request.OperationID,
		&p.Request.WorkloadID, &p.Request.ProviderID, &p.Request.IdempotencyKey, &p.Request.RequestDigest,
		&gen, &p.Request.Kind, &p.Request.TargetResourceID, &p.Request.TargetResourceUID)
	if errors.Is(err, sql.ErrNoRows) {
		return lockedCapacityPin{}, ErrKueueCapacityEvidenceFence
	}
	if err != nil {
		return lockedCapacityPin{}, err
	}
	if gen <= 0 {
		return lockedCapacityPin{}, ErrKueueCapacityEvidenceFence
	}
	p.Request.DesiredGeneration = uint64(gen)
	if p.Request != req {
		return lockedCapacityPin{}, ErrKueueCapacityEvidenceFence
	}
	return lockedCapacityPin{pin: p}, nil
}

func encodeKueueCapacityEvidence(p provider.KueuePinnedCapacityReservation) ([]byte, string, error) {
	raw, err := json.Marshal(p)
	if err != nil || len(raw) > maxCapacityEvidenceBytes {
		return nil, "", ErrKueueCapacityEvidenceFence
	}
	sum := sha256.Sum256(raw)
	return raw, "sha256:" + hex.EncodeToString(sum[:]), nil
}

func decodeKueueCapacityEvidence(raw []byte, digest string, sequence, charge int64) (provider.KueuePinnedCapacityReservation, error) {
	var p provider.KueuePinnedCapacityReservation
	if len(raw) == 0 || len(raw) > maxCapacityEvidenceBytes || sequence <= 0 || charge <= 0 {
		return p, ErrKueueCapacityEvidenceFence
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil || d.Decode(new(any)) != io.EOF {
		return provider.KueuePinnedCapacityReservation{}, ErrKueueCapacityEvidenceFence
	}
	_, check, err := encodeKueueCapacityEvidence(p)
	if err != nil || digest != check || p.Reservation.ReadSequence != uint64(sequence) || p.Reservation.ReservedBytes != charge {
		return provider.KueuePinnedCapacityReservation{}, ErrKueueCapacityEvidenceFence
	}
	return p, nil
}

// RecordKueueCapacityEvidenceCandidate is deliberately unmounted. It records
// one absolute logical reservation snapshot per Allocation, not a decrement,
// budget permit, GPU capacity authority or release. Call only with a trusted
// transaction, independently authenticated Kueue source/cluster mapping and
// CREATE request. The caller owns commit and MUST roll back on any error.
// Success is provisional until commit; never infer a charge from an ambiguous
// commit or treat an error/absence as a returned budget. No K8s I/O occurs
// under the locks. Replay is a no-op, newer evidence may only advance order
// while the exact same pinned charge is retained. No resize/release exists.
func RecordKueueCapacityEvidenceCandidate(ctx context.Context, tx *sql.Tx, namespace, allocationID string,
	req provider.Request, source provider.KueueV1Beta2QueueBindingCandidate, mapping provider.KueueCapacityByteMapping, sequence uint64,
) (provider.KueuePinnedCapacityReservation, bool, error) {
	var zero provider.KueuePinnedCapacityReservation
	if ctx == nil || tx == nil || strings.TrimSpace(namespace) == "" ||
		strings.TrimSpace(allocationID) == "" || strings.TrimSpace(allocationID) != allocationID ||
		strings.ContainsRune(allocationID, 0) || req.Validate() != nil || req.Kind != operation.Create ||
		req.DesiredGeneration > math.MaxInt64 || sequence == 0 || sequence > math.MaxInt64 {
		return zero, false, ErrKueueCapacityEvidenceFence
	}
	pins, err := lockKueueCapacityPin(ctx, tx, namespace, allocationID, req)
	if err != nil {
		return zero, false, err
	}

	var raw []byte
	var digest string
	var readSequence, charge int64
	err = tx.QueryRowContext(ctx, `
		SELECT evidence,evidence_digest,read_sequence,reserved_bytes
		FROM public.kueue_capacity_reservation_evidence
		WHERE tenant_id=$1 AND allocation_id=$2 FOR UPDATE
	`, req.TenantID, allocationID).Scan(&raw, &digest, &readSequence, &charge)
	var prior provider.KueuePinnedCapacityReservation
	found := err == nil
	switch {
	case found:
		prior, err = decodeKueueCapacityEvidence(raw, digest, readSequence, charge)
		if err != nil {
			return zero, false, err
		}
	case errors.Is(err, sql.ErrNoRows):
	default:
		return zero, false, err
	}
	next, err := provider.AdvancePinnedKueueCapacityReservation(ctx, pins, namespace, req, prior, source, mapping, sequence)
	if err != nil {
		return zero, false, fmt.Errorf("%w: %w", ErrKueueCapacityEvidenceFence, err)
	}
	if found && next == prior {
		return next, false, nil
	}
	raw, nextDigest, err := encodeKueueCapacityEvidence(next)
	if err != nil {
		return zero, false, err
	}
	var result sql.Result
	if !found {
		result, err = tx.ExecContext(ctx, `
			INSERT INTO public.kueue_capacity_reservation_evidence
			  (tenant_id,allocation_id,workload_id,provider_id,create_operation_id,namespace,desired_generation,
			   read_sequence,reserved_bytes,evidence,evidence_digest)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb,$11)
		`, req.TenantID, allocationID, req.WorkloadID, req.ProviderID, req.OperationID, namespace,
			int64(req.DesiredGeneration), int64(next.Reservation.ReadSequence), next.Reservation.ReservedBytes, raw, nextDigest)
	} else {
		result, err = tx.ExecContext(ctx, `
			UPDATE public.kueue_capacity_reservation_evidence
			SET read_sequence=$3,evidence=$4::jsonb,evidence_digest=$5
			WHERE tenant_id=$1 AND allocation_id=$2 AND read_sequence=$6 AND evidence_digest=$7
		`, req.TenantID, allocationID, int64(next.Reservation.ReadSequence), raw, nextDigest, readSequence, digest)
	}
	if err != nil {
		return zero, false, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return zero, false, ErrKueueCapacityEvidenceFence
	}
	return next, true, nil
}

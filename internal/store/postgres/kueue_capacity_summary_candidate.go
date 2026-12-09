package postgres

import (
	"context"
	"database/sql"
	"math"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// Keep the candidate bounded and fail closed rather than silently returning
// a partial subtotal. A larger scope requires a future explicit pagination
// and consistent-snapshot contract.
const maxKueueCapacitySummaryRows = 1024

// KueueCapacityEvidenceSubtotal is a retained evidence subtotal for one
// exact mapping revision and ClusterQueue incarnation. Unconfirmed lineage
// is a subset of retained evidence, never a subtraction or release. Neither
// value proves current Kueue usage, complete coverage, nor allocatable bytes.
type KueueCapacityEvidenceSubtotal struct {
	Mapping                 provider.KueueCapacityByteMapping
	ClusterQueueName        string
	ClusterQueueUID         string
	RetainedEvidenceBytes   int64
	UnconfirmedLineageBytes int64
	EvidenceRows            int
	UnconfirmedLineageRows  int
}

type kueueCapacitySummaryKey struct {
	mapping             provider.KueueCapacityByteMapping
	queueName, queueUID string
}

type kueueCapacitySummaryAccumulator struct {
	groups          []KueueCapacityEvidenceSubtotal
	index           map[kueueCapacitySummaryKey]int
	jobs, workloads map[[2]string]bool
	count           int
}

func newKueueCapacitySummaryAccumulator() *kueueCapacitySummaryAccumulator {
	return &kueueCapacitySummaryAccumulator{
		index:     make(map[kueueCapacitySummaryKey]int),
		jobs:      make(map[[2]string]bool),
		workloads: make(map[[2]string]bool),
	}
}

// Accept only a canonical reprojected snapshot; the caller independently
// verifies the stored immutable CREATE pin. Duplicate cluster-scoped source
// UIDs are ambiguous across allocations even if mapping revisions differ.
func (a *kueueCapacitySummaryAccumulator) add(snapshot provider.KueuePinnedCapacityReservation, current bool) error {
	r := snapshot.Reservation
	projection, err := provider.AdvanceKueueV1Beta2CapacityReservation(provider.KueueCapacityReservationCandidate{}, r.Source, r.Mapping, r.ReadSequence)
	if err != nil || projection != r || a.count >= maxKueueCapacitySummaryRows {
		return ErrKueueCapacityEvidenceFence
	}
	j := r.Source.Binding.Job
	p := snapshot.CreatePin
	if p.Namespace != j.Job.Namespace || p.Name != j.Job.Name || p.UID != j.Job.UID ||
		p.Request.TenantID != j.TenantID || p.Request.WorkloadID != j.WorkloadID ||
		p.Request.DesiredGeneration != j.DesiredGeneration || p.Request.Kind != operation.Create || p.Request.Validate() != nil {
		return ErrKueueCapacityEvidenceFence
	}
	jobKey := [2]string{r.Mapping.ClusterID, j.Job.UID}
	workloadKey := [2]string{r.Mapping.ClusterID, j.KueueWorkload.UID}
	if a.jobs[jobKey] || a.workloads[workloadKey] {
		return ErrKueueCapacityEvidenceFence
	}
	q := r.Source.Binding.ClusterQueue
	key := kueueCapacitySummaryKey{r.Mapping, q.Name, q.UID}
	i, found := a.index[key]
	if !found {
		i = len(a.groups)
		a.index[key] = i
		a.groups = append(a.groups, KueueCapacityEvidenceSubtotal{
			Mapping: r.Mapping, ClusterQueueName: q.Name, ClusterQueueUID: q.UID,
		})
	}
	g := &a.groups[i]
	if r.ReservedBytes <= 0 || g.RetainedEvidenceBytes > math.MaxInt64-r.ReservedBytes {
		return ErrKueueCapacityEvidenceFence
	}
	g.RetainedEvidenceBytes += r.ReservedBytes
	g.EvidenceRows++
	if !current {
		g.UnconfirmedLineageBytes += r.ReservedBytes
		g.UnconfirmedLineageRows++
	}
	a.jobs[jobKey], a.workloads[workloadKey] = true, true
	a.count++
	return nil
}

func validKueueCapacitySummaryID(v string) bool {
	return v != "" && len(v) <= 256 && strings.TrimSpace(v) == v && !strings.ContainsRune(v, 0)
}

// ReadKueueCapacityEvidenceSummaryCandidate is an unmounted, trusted,
// tenant/provider-scoped diagnostic reader. One SELECT gives a consistent
// snapshot of retained rows and current CCP lineage (not a fresh Kueue read).
// The caller supplies an authenticated scope and a transaction; no runtime
// role is granted this read. Any bad digest, ambiguous duplicate, invalid
// source, overflow or excessive scope rejects the entire result. An empty
// result means no retained evidence, NOT zero usage or free capacity.
func ReadKueueCapacityEvidenceSummaryCandidate(ctx context.Context, tx *sql.Tx, tenantID, providerID string) ([]KueueCapacityEvidenceSubtotal, error) {
	if ctx == nil || tx == nil || !validKueueCapacitySummaryID(tenantID) || !validKueueCapacitySummaryID(providerID) {
		return nil, ErrKueueCapacityEvidenceFence
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT e.evidence,e.evidence_digest,e.read_sequence,e.reserved_bytes,
		       p.namespace,p.job_name,p.job_uid,p.tenant_id,p.operation_id,
		       p.workload_id,p.provider_id,p.idempotency_key,p.request_digest,
		       p.desired_generation,p.operation_kind,p.target_resource_id,p.target_resource_uid,
		       COALESCE(w.desired_state='ACTIVE'
		          AND w.observed_phase IN ('ACCEPTED','PROVISIONING','ALLOCATED')
		          AND w.latest_allocation_id=e.allocation_id AND w.desired_generation=e.desired_generation
		          AND a.phase IN ('PENDING','BOUND')
		          AND c.allocation_id=e.allocation_id AND c.operation_kind='CREATE' AND c.status='SUCCEEDED'
		          AND c.provider_request_digest=p.request_digest AND c.idempotency_key=p.idempotency_key
		          AND c.provider_resource_id=p.namespace || '/' || p.job_name AND c.provider_resource_uid=p.job_uid,false)
		FROM public.kueue_capacity_reservation_evidence e
		LEFT JOIN public.compute_workloads w ON w.tenant_id=e.tenant_id AND w.workload_id=e.workload_id
		LEFT JOIN public.compute_allocations a ON a.tenant_id=e.tenant_id AND a.allocation_id=e.allocation_id
		  AND a.workload_id=e.workload_id AND a.provider_id=e.provider_id AND a.desired_generation=e.desired_generation
		LEFT JOIN public.compute_operations c ON c.tenant_id=e.tenant_id AND c.compute_operation_id=e.create_operation_id
		  AND c.workload_id=e.workload_id AND c.provider_id=e.provider_id AND c.desired_generation=e.desired_generation
		LEFT JOIN public.kueue_job_create_pins p ON p.namespace=e.namespace AND p.tenant_id=e.tenant_id
		  AND p.operation_id=e.create_operation_id AND p.workload_id=e.workload_id
		  AND p.provider_id=e.provider_id AND p.desired_generation=e.desired_generation AND p.operation_kind='CREATE'
		WHERE e.tenant_id=$1 AND e.provider_id=$2
		ORDER BY e.allocation_id LIMIT $3
	`, tenantID, providerID, maxKueueCapacitySummaryRows+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	a := newKueueCapacitySummaryAccumulator()
	for rows.Next() {
		var raw []byte
		var digest string
		var seq, charge, gen int64
		var pin provider.KueueCreatePin
		var current bool
		if err := rows.Scan(&raw, &digest, &seq, &charge,
			&pin.Namespace, &pin.Name, &pin.UID, &pin.Request.TenantID, &pin.Request.OperationID,
			&pin.Request.WorkloadID, &pin.Request.ProviderID, &pin.Request.IdempotencyKey, &pin.Request.RequestDigest,
			&gen, &pin.Request.Kind, &pin.Request.TargetResourceID, &pin.Request.TargetResourceUID, &current); err != nil {
			return nil, err
		}
		if gen <= 0 || pin.Request.TenantID != tenantID || pin.Request.ProviderID != providerID {
			return nil, ErrKueueCapacityEvidenceFence
		}
		pin.Request.DesiredGeneration = uint64(gen)
		snapshot, err := decodeKueueCapacityEvidence(raw, digest, seq, charge)
		if err != nil || snapshot.CreatePin != pin {
			return nil, ErrKueueCapacityEvidenceFence
		}
		if err := a.add(snapshot, current); err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return a.groups, nil
}

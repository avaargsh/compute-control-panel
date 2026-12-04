package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/operation"
)

var (
	ErrPDCleanupBlocked   = errors.New("PD cleanup denied by owner, revocation, generation, allocation or CREATE pin")
	ErrPDCleanupUncertain = errors.New("PD cleanup side effect needs inspect-first reconciliation")
)

const pdCleanupRequestedV1 = "compute.pd.operation.cleanup_requested.v1"

// PDCleanupLease binds an immutable promoted intent to a dedicated same-generation
// compensating DELETE. It does not advance Workload or Allocation state.
type PDCleanupLease struct {
	Promotion PDPromotion
	Proposal  pd.Proposal
	Operation operation.Operation
}

func pdCleanupID(intentID string) string      { return "pd-operation-cleanup-" + intentID }
func pdCleanupEventID(intentID string) string { return "pd-cleanup-event-" + intentID }

// readPDCleanupSourceLocked deliberately requires explicit independent revocation,
// not merely expiry of the original admission grant. A replacement candidate or
// restored authority cannot authorize cleanup. Owner is authenticated by the
// calling control-plane service, never taken from a tenant request body.
func readPDCleanupSourceLocked(ctx context.Context, tx *sql.Tx, owner PDIntentOwner, intentID string) (PDCleanupLease, error) {
	return readPDCleanupSource(ctx, tx, owner, intentID, true)
}

// The historical form is only for read-only recovery of an accepted event.
// It never grants dispatch: all mutating entrypoints use the locked form.
func readPDCleanupSource(ctx context.Context, tx *sql.Tx, owner PDIntentOwner, intentID string, authorize bool) (PDCleanupLease, error) {
	var workload string
	var generation int64
	err := tx.QueryRowContext(ctx, `SELECT workload_id,target_generation FROM public.compute_pd_intents
		WHERE intent_id=$1 AND tenant_id=$2 AND project_id=$3 AND owner_service=$4
		AND owner_resource_type=$5 AND owner_resource_id=$6`, intentID, owner.TenantID,
		owner.ProjectID, owner.Service, owner.ResourceType, owner.ResourceID).Scan(&workload, &generation)
	if errors.Is(err, sql.ErrNoRows) {
		return PDCleanupLease{}, ErrPDCleanupBlocked
	}
	if err != nil {
		return PDCleanupLease{}, fmt.Errorf("resolve cleanup intent: %w", err)
	}
	if authorize {
		current, state, err := lockPDIntentWorkload(ctx, tx, owner, workload)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (current != generation || state != "ACTIVE")) {
			return PDCleanupLease{}, ErrPDCleanupBlocked
		}
		if err != nil {
			return PDCleanupLease{}, fmt.Errorf("lock cleanup workload: %w", err)
		}
	}
	intent, err := readPDIntent(ctx, tx, owner, workload, uint64(generation))
	if err != nil {
		return PDCleanupLease{}, fmt.Errorf("read cleanup intent: %w", err)
	}
	promotion, err := readPDPromotion(ctx, tx, owner, workload, intentID)
	if err != nil {
		return PDCleanupLease{}, fmt.Errorf("read cleanup promotion: %w", err)
	}
	if intent.Candidate.IntentID != intentID || !singleGPUStagingShape(intent.Candidate) ||
		promotion.Generation != intent.Candidate.Generation || promotion.ProviderID != intent.ProviderID ||
		promotion.PoolID != intent.Candidate.Scope.Pool {
		return PDCleanupLease{}, ErrPDCleanupBlocked
	}
	allocation := promotion.AllocationID
	createLock := ""
	if authorize {
		createLock = " FOR SHARE"
		// Keep the revocation and current PENDING Allocation locked throughout any
		// side effect. No authority from the expired original grant is reused.
		err = tx.QueryRowContext(ctx, `SELECT a.allocation_id
		FROM public.compute_pd_intents i JOIN public.compute_pd_intent_fences f
		ON f.workload_id=i.workload_id AND f.tenant_id=i.tenant_id AND f.project_id=i.project_id
		AND f.provider_id=i.provider_id AND f.target_generation=i.target_generation
		AND f.candidate=i.candidate AND f.fence_version>i.fence_version AND f.revoked
		JOIN public.compute_workloads w ON w.workload_id=i.workload_id AND w.tenant_id=i.tenant_id
		JOIN public.compute_allocations a ON a.allocation_id=w.latest_allocation_id AND a.tenant_id=w.tenant_id
		AND a.workload_id=w.workload_id AND a.desired_generation=i.target_generation AND a.provider_id=i.provider_id
		WHERE i.intent_id=$1 AND a.allocation_id=$2 AND a.phase='PENDING'
		FOR SHARE OF f,a`, intentID, promotion.AllocationID).Scan(&allocation)
		if errors.Is(err, sql.ErrNoRows) {
			return PDCleanupLease{}, ErrPDCleanupBlocked
		}
		if err != nil {
			return PDCleanupLease{}, fmt.Errorf("lock cleanup source and allocation: %w", err)
		}
	}
	create, err := scanOperation(tx.QueryRowContext(ctx, "SELECT "+operationColumns+
		" FROM public.compute_operations WHERE tenant_id=$1 AND compute_operation_id=$2"+createLock,
		owner.TenantID, promotion.OperationID))
	if err != nil {
		return PDCleanupLease{}, fmt.Errorf("read original CREATE: %w", err)
	}
	if create.Kind != operation.Create || create.Status != operation.Succeeded ||
		create.AllocationID != allocation || create.Generation != promotion.Generation ||
		create.WorkloadID != workload || create.ProviderID != promotion.ProviderID ||
		create.IdempotencyKey != "pd-create-"+intentID || create.RequestDigest != "sha256:"+intentID {
		return PDCleanupLease{}, ErrPDCleanupBlocked
	}
	ns, name, ok := strings.Cut(create.ProviderResourceID, "/")
	if !ok || ns == "" || name == "" || strings.Contains(name, "/") || create.ProviderResourceUID == "" {
		return PDCleanupLease{}, ErrPDCleanupBlocked
	}
	// The CREATE pin is immutable. Do not lock it here: the independent
	// restricted binding connection locks that same pin to insert a tombstone.
	var pin bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM public.kueue_job_create_pins
		WHERE namespace=$1 AND job_name=$2 AND job_uid=$3 AND tenant_id=$4 AND operation_id=$5
		AND workload_id=$6 AND provider_id=$7 AND desired_generation=$8 AND request_digest=$9
		AND idempotency_key=$10 AND operation_kind='CREATE' AND target_resource_id='' AND target_resource_uid='')`,
		ns, name, create.ProviderResourceUID, create.TenantID, create.ID, workload,
		create.ProviderID, create.Generation, create.RequestDigest, create.IdempotencyKey).Scan(&pin)
	if err != nil {
		return PDCleanupLease{}, fmt.Errorf("read original CREATE pin: %w", err)
	}
	if !pin {
		return PDCleanupLease{}, ErrPDCleanupBlocked
	}
	o := operation.Operation{
		ID: pdCleanupID(intentID), TenantID: owner.TenantID, WorkloadID: workload,
		AllocationID: allocation, ProviderID: promotion.ProviderID, Generation: promotion.Generation,
		IdempotencyKey: "pd-delete-" + intentID, RequestDigest: create.RequestDigest,
		Kind: operation.Delete, Status: operation.Pending, Version: 1,
		TargetResourceID: create.ProviderResourceID, TargetResourceUID: create.ProviderResourceUID,
	}
	if o.Validate() != nil {
		return PDCleanupLease{}, ErrPDCleanupBlocked
	}
	return PDCleanupLease{Promotion: promotion, Proposal: intent.Candidate, Operation: o}, nil
}

func pdCleanupPayload(s PDCleanupLease) ([]byte, error) {
	o := s.Operation
	return json.Marshal(map[string]any{
		"intent_id": s.Promotion.IntentID, "create_operation_id": s.Promotion.OperationID,
		"operation_id": o.ID, "allocation_id": o.AllocationID, "workload_id": o.WorkloadID,
		"provider_id": o.ProviderID, "desired_generation": o.Generation, "operation_kind": o.Kind,
		"request_digest": o.RequestDigest, "target_resource_id": o.TargetResourceID,
		"target_resource_uid": o.TargetResourceUID,
	})
}

func readAcceptedPDCleanup(ctx context.Context, tx *sql.Tx, s PDCleanupLease, lock bool) (PDCleanupLease, error) {
	lockClause := ""
	if lock {
		lockClause = " FOR UPDATE"
	}
	o, err := scanOperation(tx.QueryRowContext(ctx, "SELECT "+operationColumns+
		" FROM public.compute_operations WHERE tenant_id=$1 AND compute_operation_id=$2"+lockClause, s.Operation.TenantID, s.Operation.ID))
	if err != nil {
		return PDCleanupLease{}, err
	}
	if o.ID != s.Operation.ID || !sameOperationIntent(o, s.Operation) {
		return PDCleanupLease{}, ErrPDCleanupBlocked
	}
	payload, err := pdCleanupPayload(s)
	if err != nil {
		return PDCleanupLease{}, err
	}
	var exact bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM public.compute_outbox_events
		WHERE event_id=$1 AND producer=$2 AND tenant_id=$3 AND aggregate_type='compute_operation'
		AND aggregate_id=$4 AND aggregate_version=1 AND schema_version=1 AND event_type=$5
		AND causation_id=$6 AND payload=$7::jsonb)`, pdCleanupEventID(s.Promotion.IntentID), producerName,
		o.TenantID, o.ID, pdCleanupRequestedV1, s.Promotion.OperationEventID, payload).Scan(&exact)
	if err != nil {
		return PDCleanupLease{}, err
	}
	if !exact {
		return PDCleanupLease{}, ErrAcceptanceIncomplete
	}
	s.Operation = o
	return s, nil
}

// AcceptPDCleanupOperation derives the operation and exact historical UID from
// canonical records, not input. It accepts only an independently revoked,
// still-current, PENDING staging generation with a completed, pinned CREATE.
// This reserved intent is never published to the ordinary DELETE dispatcher.
func (r *Repository) AcceptPDCleanupOperation(ctx context.Context, owner PDIntentOwner, intentID, correlationID string) (PDCleanupLease, bool, error) {
	if r == nil || r.db == nil || !validPDIntentOwner(owner) || !validPDIntentDigest(intentID) || !outboxLabel(correlationID) {
		return PDCleanupLease{}, false, operation.ErrInvalid
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return PDCleanupLease{}, false, err
	}
	defer tx.Rollback()
	s, err := readPDCleanupSourceLocked(ctx, tx, owner, intentID)
	if err != nil {
		return PDCleanupLease{}, false, err
	}
	o := s.Operation
	var existing bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM public.compute_operations
		WHERE compute_operation_id=$1 OR (tenant_id=$2 AND idempotency_key=$3))`, o.ID, o.TenantID, o.IdempotencyKey).Scan(&existing); err != nil {
		return PDCleanupLease{}, false, err
	}
	if existing {
		s, err = readAcceptedPDCleanup(ctx, tx, s, true)
		if err != nil {
			return PDCleanupLease{}, false, err
		}
		if err := tx.Commit(); err != nil {
			return PDCleanupLease{}, false, err
		}
		return s, false, nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO public.compute_operations(compute_operation_id,tenant_id,workload_id,allocation_id,
		provider_id,operation_kind,desired_generation,provider_request_digest,idempotency_key,version,fence_token,status,
		target_resource_id,target_resource_uid) VALUES($1,$2,$3,$4,$5,'DELETE',$6,$7,$8,1,0,'PENDING',$9,$10)`,
		o.ID, o.TenantID, o.WorkloadID, o.AllocationID, o.ProviderID, o.Generation, o.RequestDigest, o.IdempotencyKey, o.TargetResourceID, o.TargetResourceUID)
	if err != nil {
		return PDCleanupLease{}, false, err
	}
	payload, err := pdCleanupPayload(s)
	if err != nil {
		return PDCleanupLease{}, false, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO public.compute_outbox_events(event_id,producer,event_type,schema_version,
		tenant_id,aggregate_type,aggregate_id,aggregate_version,occurred_at,correlation_id,causation_id,payload,delivery_state)
		VALUES($1,$2,$3,1,$4,'compute_operation',$5,1,clock_timestamp(),$6,$7,$8::jsonb,'PENDING')`,
		pdCleanupEventID(intentID), producerName, pdCleanupRequestedV1, o.TenantID, o.ID, correlationID, s.Promotion.OperationEventID, payload)
	if err != nil {
		return PDCleanupLease{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return PDCleanupLease{}, false, err
	}
	return s, true, nil
}

func (r *Repository) withPDCleanupLease(ctx context.Context, owner PDIntentOwner, intentID string, version uint64,
	worker string, token uint64, ttl time.Duration, transition func(context.Context, *sql.Tx, PDCleanupLease, time.Time) (PDCleanupLease, error)) (PDCleanupLease, error) {
	if r == nil || r.db == nil || !validPDIntentOwner(owner) || !validPDIntentDigest(intentID) ||
		!validPDWorker(worker, version, token, ttl) {
		return PDCleanupLease{}, operation.ErrInvalid
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return PDCleanupLease{}, err
	}
	defer tx.Rollback()
	s, err := readPDCleanupSourceLocked(ctx, tx, owner, intentID)
	if err != nil {
		return PDCleanupLease{}, err
	}
	s, err = readAcceptedPDCleanup(ctx, tx, s, true)
	if err != nil {
		return PDCleanupLease{}, fmt.Errorf("lock accepted cleanup: %w", err)
	}
	if s.Operation.Version != version {
		return PDCleanupLease{}, operation.ErrStale
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
		return PDCleanupLease{}, err
	}
	next, err := transition(ctx, tx, s, now)
	if err != nil {
		return PDCleanupLease{}, err
	}
	if err := tx.Commit(); err != nil {
		return PDCleanupLease{}, err
	}
	return next, nil
}

func (r *Repository) ClaimPDCleanupOperation(ctx context.Context, owner PDIntentOwner, intentID string, version uint64, worker string, ttl time.Duration) (PDCleanupLease, error) {
	return r.withPDCleanupLease(ctx, owner, intentID, version, worker, 0, ttl, func(ctx context.Context, tx *sql.Tx, s PDCleanupLease, now time.Time) (PDCleanupLease, error) {
		next, err := s.Operation.Claim(version, worker, now, ttl)
		if err != nil {
			return PDCleanupLease{}, err
		}
		if err := writePDLeaseTransition(ctx, tx, s.Operation, next); err != nil {
			return PDCleanupLease{}, err
		}
		s.Operation = next
		return s, nil
	})
}

func (r *Repository) StartPDCleanupOperation(ctx context.Context, owner PDIntentOwner, intentID string, version uint64, worker string, token uint64) (PDCleanupLease, error) {
	if token == 0 {
		return PDCleanupLease{}, operation.ErrInvalid
	}
	return r.withPDCleanupLease(ctx, owner, intentID, version, worker, token, time.Millisecond, func(ctx context.Context, tx *sql.Tx, s PDCleanupLease, now time.Time) (PDCleanupLease, error) {
		next, err := s.Operation.Start(version, worker, token, now)
		if err != nil {
			return PDCleanupLease{}, err
		}
		if err := writePDLeaseTransition(ctx, tx, s.Operation, next); err != nil {
			return PDCleanupLease{}, err
		}
		s.Operation = next
		return s, nil
	})
}

// WithCurrentPDCleanupFence holds the Workload, revoked source, Allocation,
// CREATE and DELETE locks across a bounded external call. Even acknowledged
// DELETE remains IN_FLIGHT until independent Inspect. Any ambiguous effect
// becomes UNKNOWN, or remains leased until expiration if PostgreSQL fails.
func (r *Repository) WithCurrentPDCleanupFence(ctx context.Context, owner PDIntentOwner, intentID string, version uint64, worker string, token uint64,
	apply func(context.Context, PDCleanupLease) error) (PDCleanupLease, error) {
	if apply == nil || token == 0 {
		return PDCleanupLease{}, operation.ErrInvalid
	}
	var effectErr error
	var invoked bool
	s, err := r.withPDCleanupLease(ctx, owner, intentID, version, worker, token, time.Millisecond, func(ctx context.Context, tx *sql.Tx, s PDCleanupLease, now time.Time) (PDCleanupLease, error) {
		o := s.Operation
		if o.Status != operation.InFlight {
			return PDCleanupLease{}, operation.ErrTransition
		}
		if o.LeaseOwner != worker || o.FenceToken != token {
			return PDCleanupLease{}, operation.ErrStaleLease
		}
		remaining := o.LeaseExpiresAt.Sub(now)
		if remaining < time.Millisecond {
			return PDCleanupLease{}, operation.ErrLeaseExpired
		}
		callCtx, cancel := context.WithTimeout(ctx, remaining)
		defer cancel()
		invoked = true
		effectErr = apply(callCtx, s)
		if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
			return PDCleanupLease{}, err
		}
		if effectErr == nil && now.Before(o.LeaseExpiresAt) {
			return s, nil
		}
		if effectErr == nil {
			effectErr = operation.ErrLeaseExpired
		}
		var next operation.Operation
		var err error
		if now.Before(o.LeaseExpiresAt) {
			next, err = o.MarkUnknown(version, worker, token, now)
		} else {
			next, err = o.ExpireLease(version, now)
		}
		if err != nil {
			return PDCleanupLease{}, err
		}
		if err := writePDLeaseTransition(ctx, tx, o, next); err != nil {
			return PDCleanupLease{}, err
		}
		s.Operation = next
		return s, nil
	})
	if err != nil && invoked {
		return PDCleanupLease{}, fmt.Errorf("%w: %w", ErrPDCleanupUncertain, err)
	}
	if effectErr != nil {
		return s, fmt.Errorf("%w: %w", ErrPDCleanupUncertain, effectErr)
	}
	return s, err
}

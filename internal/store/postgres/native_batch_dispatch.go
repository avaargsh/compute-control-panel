package postgres

import (
	"context"
	"database/sql"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/identity"
	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// NativeBatchStart is the committed journal lease and exact prepared provider
// input. Only the dedicated native owner path may use this entry; Agent-
// originated Runtime/Claim requests still require independent Guard authority.
type NativeBatchStart struct {
	Operation operation.Operation
	Batch     provider.BoundedBatchCandidate
	Provider  ProviderRecord
}

func nativeScopeAllowed(grant identity.NativeBatchGrant, tenant string, scope WorkloadDeleteScope, caller AcceptedCaller, digest string) bool {
	return grant.Validate() == nil && tenant == grant.TenantID && scope.ProjectID == grant.ProjectID && scope.OwnerService == identity.NativeBatchService && scope.OwnerResourceType == identity.NativeBatchResourceType && scope.OwnerResourceID != "" && caller.Subject == grant.Subject && caller.RequestDigest == digest
}

func nativeCreateScope(c CreateWakeupCandidate) WorkloadDeleteScope {
	return WorkloadDeleteScope{ProjectID: c.Intent.ProjectID, OwnerService: c.Intent.OwnerRef.Service, OwnerResourceType: c.Intent.OwnerRef.ResourceType, OwnerResourceID: c.Intent.OwnerRef.ResourceID}
}

func checkNativeClass(grant identity.NativeBatchGrant, class provider.JobPreviewPolicy, c CreateWakeupCandidate) error {
	d, err := provider.BoundedBatchCapabilityDigest(class)
	if err != nil || d != grant.CapabilityDigest || c.Provider.ProviderID != grant.ProviderID || c.Provider.CapabilityDigest != d ||
		c.Acceptance.Allocation.PoolID != grant.PoolID || class.TenantID != grant.TenantID || class.ProjectID != grant.ProjectID || class.ProviderID != grant.ProviderID || class.PoolID != grant.PoolID {
		return identity.ErrNativeBatchDenied
	}
	return nil
}

// checkNativeDirectory reads the authoritative current service and grant. The
// claim/start variant holds both rows with FOR SHARE in the same transaction
// as the journal CAS. It requires an operator repository login explicitly
// provisioned for that lock; missing privileges must fail closed.
func checkNativeDirectory(ctx context.Context, tx *sql.Tx, g identity.NativeBatchGrant, lock bool) error {
	q := `SELECT i.tenant_id,i.service_name,i.status,i.not_before,i.expires_at,
		p.status,p.not_before,p.expires_at
		FROM public.compute_service_identities i JOIN public.compute_service_project_grants p
		ON p.spiffe_id=i.spiffe_id AND p.tenant_id=i.tenant_id
		WHERE i.spiffe_id=$1 AND p.project_id=$2`
	if lock {
		q += " FOR SHARE OF i,p"
	}
	var tenant, service, is, ps string
	var in, pn time.Time
	var ie, pe sql.NullTime
	if err := tx.QueryRowContext(ctx, q, g.Subject, g.ProjectID).Scan(&tenant, &service, &is, &in, &ie, &ps, &pn, &pe); err != nil {
		return identity.ErrNativeBatchDenied
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return err
	}
	if tenant != g.TenantID || service != identity.NativeBatchService || is != "ACTIVE" || ps != "ACTIVE" || in.After(now) || pn.After(now) || (ie.Valid && !ie.Time.After(now)) || (pe.Valid && !pe.Time.After(now)) {
		return identity.ErrNativeBatchDenied
	}
	return nil
}

func claimStartNative(ctx context.Context, tx *sql.Tx, current operation.Operation, owner string, ttl time.Duration) (operation.Operation, error) {
	leased, err := transitionOperationLocked(ctx, tx, current, func(o operation.Operation, now time.Time) (operation.Operation, error) {
		return o.Claim(o.Version, owner, now, ttl)
	})
	if err != nil {
		return operation.Operation{}, err
	}
	return transitionOperationLocked(ctx, tx, leased, func(o operation.Operation, now time.Time) (operation.Operation, error) {
		return o.Start(o.Version, owner, leased.FenceToken, now)
	})
}

// StartNativeBatchCreate commits both lease transitions only after the exact
// accepted event, original caller, current project grant, registered class
// and workload/pool/provider graph are revalidated under the existing locks.
// No external API call runs inside the transaction.
func (r *Repository) StartNativeBatchCreate(ctx context.Context, g identity.NativeBatchGrant, eventID, owner string, ttl time.Duration, class provider.JobPreviewPolicy, route provider.KueueQueueRouteObservation) (NativeBatchStart, error) {
	var zero NativeBatchStart
	if g.Validate() != nil || !outboxLabel(eventID) || !outboxLabel(owner) || !operation.ValidLeaseTTL(ttl) {
		return zero, operation.ErrInvalid
	}
	expected, err := r.GetAcceptedCreateWakeup(ctx, g.TenantID, eventID)
	if err != nil {
		return zero, err
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	c, err := r.lockAcceptedCreateWakeup(ctx, tx, expected)
	if err != nil {
		return zero, err
	}
	o := c.Acceptance.Operation
	caller, err := readAcceptedCallerTx(ctx, tx, o.TenantID, o.ID)
	if err != nil {
		return zero, err
	}
	if !nativeScopeAllowed(g, o.TenantID, nativeCreateScope(c), caller, c.Acceptance.Workload.RequestDigest) {
		return zero, identity.ErrNativeBatchDenied
	}
	if err := checkNativeClass(g, class, c); err != nil {
		return zero, err
	}
	if err := checkNativeDirectory(ctx, tx, g, true); err != nil {
		return zero, err
	}
	batch, err := provider.PrepareBoundedBatchCandidate(acceptedBatchRequest(o), c.Intent, c.Acceptance.Allocation.PoolID, g.CapabilityDigest, class, route)
	if err != nil {
		return zero, err
	}
	started, err := claimStartNative(ctx, tx, o, owner, ttl)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return NativeBatchStart{Operation: started, Batch: batch, Provider: c.Provider}, nil
}

// StartNativeBatchDelete resolves the original accepted CREATE from the
// accepted DELETE event, never from a caller-selected Job or create ID.
// A provider drain must not block teardown. Current DELETE authority is
// checked independently, under the same operation and scope locks.
func (r *Repository) StartNativeBatchDelete(ctx context.Context, g identity.NativeBatchGrant, eventID, owner string, ttl time.Duration, class provider.JobPreviewPolicy) (NativeBatchStart, error) {
	var zero NativeBatchStart
	if g.Validate() != nil || !outboxLabel(eventID) || !outboxLabel(owner) || !operation.ValidLeaseTTL(ttl) {
		return zero, operation.ErrInvalid
	}
	expected, err := r.GetAcceptedDeleteEvent(ctx, g.TenantID, eventID)
	if err != nil {
		return zero, err
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	o, err := scanOperation(tx.QueryRowContext(ctx, "SELECT "+operationColumns+" FROM public.compute_operations WHERE tenant_id=$1 AND compute_operation_id=$2 FOR UPDATE", g.TenantID, expected.ID))
	if err != nil {
		return zero, err
	}
	if o.Version != expected.Version || o.Status != operation.Pending {
		return zero, operation.ErrStale
	}
	if err := verifyAcceptedDeleteDispatch(ctx, tx, o, eventID); err != nil {
		return zero, err
	}
	history, err := r.nativeDeleteHistory(ctx, tx, g, o, eventID, class)
	if err != nil {
		return zero, err
	}
	if err := checkNativeDirectory(ctx, tx, g, true); err != nil {
		return zero, err
	}
	started, err := claimStartNative(ctx, tx, o, owner, ttl)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	history.Operation = started
	return history, nil
}

// CheckNativeBatchEffect is a last read-only preflight after the claim/start
// commit. It is not an atomic Kubernetes admission grant. A production
// effect must also be protected at the Kubernetes admission boundary.
func (r *Repository) CheckNativeBatchEffect(ctx context.Context, g identity.NativeBatchGrant, started operation.Operation) error {
	if g.Validate() != nil || started.TenantID != g.TenantID || started.ProviderID != g.ProviderID || started.Status != operation.InFlight {
		return identity.ErrNativeBatchDenied
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := scanOperation(tx.QueryRowContext(ctx, "SELECT "+operationColumns+" FROM public.compute_operations WHERE tenant_id=$1 AND compute_operation_id=$2", g.TenantID, started.ID))
	if err != nil {
		return err
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return err
	}
	if !sameOperationIntent(current, started) || current.Version != started.Version || current.FenceToken != started.FenceToken || current.LeaseOwner != started.LeaseOwner || current.Status != operation.InFlight || !current.LeaseExpiresAt.After(now) {
		return operation.ErrStale
	}
	var scope WorkloadDeleteScope
	var generation uint64
	var requestDigest, poolID, providerID string
	err = tx.QueryRowContext(ctx, `SELECT w.project_id,w.owner_service,w.owner_resource_type,w.owner_resource_id,w.desired_generation,w.request_digest,a.pool_id,a.provider_id
		FROM public.compute_workloads w JOIN public.compute_allocations a ON a.tenant_id=w.tenant_id AND a.allocation_id=w.latest_allocation_id AND a.workload_id=w.workload_id
		WHERE w.tenant_id=$1 AND w.workload_id=$2`, g.TenantID, current.WorkloadID).Scan(&scope.ProjectID, &scope.OwnerService, &scope.OwnerResourceType, &scope.OwnerResourceID, &generation, &requestDigest, &poolID, &providerID)
	if err != nil {
		return err
	}
	if generation != current.Generation || poolID != g.PoolID || providerID != g.ProviderID {
		return operation.ErrStale
	}
	if current.Kind == operation.Delete {
		requestDigest, err = scopedDeleteRequestDigest(scope, current)
		if err != nil {
			return err
		}
	} else if current.Kind != operation.Create {
		return identity.ErrNativeBatchDenied
	}
	caller, err := readAcceptedCallerTx(ctx, tx, current.TenantID, current.ID)
	if err != nil {
		return err
	}
	if !nativeScopeAllowed(g, current.TenantID, scope, caller, requestDigest) {
		return identity.ErrNativeBatchDenied
	}
	if err := checkNativeDirectory(ctx, tx, g, false); err != nil {
		return err
	}
	pr, err := scanProvider(tx.QueryRowContext(ctx, "SELECT "+providerRecordColumns+" FROM public.compute_providers WHERE provider_id=$1", g.ProviderID))
	if err != nil {
		return err
	}
	if pr.CapabilityDigest != g.CapabilityDigest || (current.Kind == operation.Create && pr.State != ProviderRegistered) {
		return identity.ErrNativeBatchDenied
	}
	return tx.Commit()
}

// nativeDeleteHistory binds DELETE and source CREATE to the same native scope
// and exact historic class. No project grant is inferred from source status.
func (r *Repository) nativeDeleteHistory(ctx context.Context, tx *sql.Tx, g identity.NativeBatchGrant, o operation.Operation, eventID string, class provider.JobPreviewPolicy) (NativeBatchStart, error) {
	var zero NativeBatchStart
	var createEvent string
	if err := tx.QueryRowContext(ctx, `SELECT ce.event_id FROM public.compute_outbox_events de JOIN public.compute_outbox_events ce
		ON ce.tenant_id=de.tenant_id AND ce.aggregate_id=de.payload->>'create_operation_id'
		WHERE de.tenant_id=$1 AND de.event_id=$2 AND ce.producer=$3 AND ce.aggregate_type='compute_operation' AND ce.aggregate_version=1 AND ce.event_type=$4 AND ce.schema_version=1`, g.TenantID, eventID, producerName, operationPendingV1).Scan(&createEvent); err != nil {
		return zero, err
	}
	c, err := r.readAcceptedCreateRecord(ctx, tx, g.TenantID, createEvent)
	if err != nil {
		return zero, err
	}
	source := c.Acceptance.Operation
	if source.Status != operation.Succeeded || source.ProviderResourceID != o.TargetResourceID || source.ProviderResourceUID != o.TargetResourceUID || source.WorkloadID != o.WorkloadID || source.ProviderID != o.ProviderID {
		return zero, identity.ErrNativeBatchDenied
	}
	scope := nativeCreateScope(c)
	original, err := readAcceptedCallerTx(ctx, tx, g.TenantID, source.ID)
	if err != nil {
		return zero, err
	}
	if !nativeScopeAllowed(g, o.TenantID, scope, original, c.Acceptance.Workload.RequestDigest) {
		return zero, identity.ErrNativeBatchDenied
	}
	caller, err := readAcceptedCallerTx(ctx, tx, g.TenantID, o.ID)
	if err != nil {
		return zero, err
	}
	digest, err := scopedDeleteRequestDigest(scope, o)
	if err != nil {
		return zero, err
	}
	if !nativeScopeAllowed(g, o.TenantID, scope, caller, digest) {
		return zero, identity.ErrNativeBatchDenied
	}
	if err := checkNativeClass(g, class, c); err != nil {
		return zero, err
	}
	batch, err := provider.PrepareHistoricalBoundedBatchCandidate(acceptedBatchRequest(source), c.Intent, c.Acceptance.Allocation.PoolID, g.CapabilityDigest, class, true)
	if err != nil {
		return zero, err
	}
	return NativeBatchStart{Operation: o, Batch: batch, Provider: c.Provider}, nil
}

// nativeCreateHistory resolves the exact native accepted CREATE and
// original caller. It does not grant a lease or issue provider effects.
func (r *Repository) nativeCreateHistory(ctx context.Context, tx *sql.Tx, g identity.NativeBatchGrant, eventID string, class provider.JobPreviewPolicy) (NativeBatchStart, error) {
	var zero NativeBatchStart
	c, err := r.readAcceptedCreateRecord(ctx, tx, g.TenantID, eventID)
	if err != nil {
		return zero, err
	}
	o := c.Acceptance.Operation
	if o.Status == operation.Pending {
		return zero, operation.ErrStale
	}
	caller, err := readAcceptedCallerTx(ctx, tx, g.TenantID, o.ID)
	if err != nil {
		return zero, err
	}
	if !nativeScopeAllowed(g, o.TenantID, nativeCreateScope(c), caller, c.Acceptance.Workload.RequestDigest) {
		return zero, identity.ErrNativeBatchDenied
	}
	if err := checkNativeClass(g, class, c); err != nil {
		return zero, err
	}
	batch, err := provider.PrepareHistoricalBoundedBatchCandidate(acceptedBatchRequest(o), c.Intent, c.Acceptance.Allocation.PoolID, g.CapabilityDigest, class, o.Status == operation.Succeeded)
	if err != nil {
		return zero, err
	}
	return NativeBatchStart{Operation: o, Batch: batch, Provider: c.Provider}, nil
}

// ReadNativeBatchStatus binds a current, successful native CREATE from a
// tenant-scoped journal snapshot to its exact immutable accepted event and
// class. Unlike recovery, a user-facing read requires the current directory
// grant and an ACTIVE current Workload. No lease or DB write is taken.
func (r *Repository) ReadNativeBatchStatus(ctx context.Context, g identity.NativeBatchGrant, expected operation.Operation, class provider.JobPreviewPolicy) (NativeBatchStart, error) {
	var zero NativeBatchStart
	if g.Validate() != nil || expected.Validate() != nil || expected.TenantID != g.TenantID ||
		expected.ProviderID != g.ProviderID || expected.Kind != operation.Create || expected.Status != operation.Succeeded ||
		expected.ProviderResourceID == "" || expected.ProviderResourceUID == "" {
		return zero, identity.ErrNativeBatchDenied
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	if err := checkNativeDirectory(ctx, tx, g, false); err != nil {
		return zero, err
	}
	var eventID string
	err = tx.QueryRowContext(ctx, `SELECT e.event_id FROM public.compute_outbox_events e
		JOIN public.compute_operations o ON o.tenant_id=e.tenant_id AND o.compute_operation_id=e.aggregate_id
		JOIN public.compute_workloads w ON w.tenant_id=o.tenant_id AND w.workload_id=o.workload_id
		WHERE e.tenant_id=$1 AND o.compute_operation_id=$2 AND w.workload_id=$3
		AND w.desired_state='ACTIVE' AND w.desired_generation=o.desired_generation AND w.latest_allocation_id=o.allocation_id
		AND o.operation_kind='CREATE' AND o.status='SUCCEEDED'
		AND e.producer=$4 AND e.aggregate_type='compute_operation' AND e.aggregate_version=1
		AND e.event_type=$5 AND e.schema_version=1`, g.TenantID, expected.ID, expected.WorkloadID, producerName, operationPendingV1).Scan(&eventID)
	if err != nil {
		return zero, err
	}
	history, err := r.nativeCreateHistory(ctx, tx, g, eventID, class)
	if err != nil {
		return zero, err
	}
	o := history.Operation
	if o.ID != expected.ID || !sameOperationIntent(o, expected) || o.Version != expected.Version || o.Status != expected.Status ||
		o.ProviderResourceID != expected.ProviderResourceID || o.ProviderResourceUID != expected.ProviderResourceUID {
		return zero, operation.ErrStale
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return history, nil
}

// ReadNativeBatchRecovery resolves the exact native accepted history for the
// inspect-only recovery worker. Directory revocation does not suppress
// reconciliation of a previously possible effect.
func (r *Repository) ReadNativeBatchRecovery(ctx context.Context, g identity.NativeBatchGrant, eventID string, kind operation.Kind, class provider.JobPreviewPolicy) (NativeBatchStart, error) {
	var zero NativeBatchStart
	if g.Validate() != nil || !outboxLabel(eventID) {
		return zero, identity.ErrNativeBatchDenied
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	var history NativeBatchStart
	switch kind {
	case operation.Create:
		history, err = r.nativeCreateHistory(ctx, tx, g, eventID, class)
		if err != nil {
			return zero, err
		}
	case operation.Delete:
		o, _, err := readAcceptedDeleteEvent(ctx, tx, g.TenantID, eventID)
		if err != nil {
			return zero, err
		}
		if o.Status == operation.Pending {
			return zero, operation.ErrStale
		}
		history, err = r.nativeDeleteHistory(ctx, tx, g, o, eventID, class)
		if err != nil {
			return zero, err
		}
	default:
		return zero, operation.ErrInvalid
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return history, nil
}

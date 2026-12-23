package postgres

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

// AcceptedCaller records the verified first ingress subject and canonical
// authorization request digest, not an authenticated user, Permit or grant.
// Only authenticated API ingress supplies it; internal non-protected
// fixtures may omit it. Missing provenance is never reconstructed on replay.
type AcceptedCaller struct {
	Subject       string
	RequestDigest string
}

func (c AcceptedCaller) validate() error {
	if c == (AcceptedCaller{}) {
		return nil
	}
	if len(c.Subject) == 0 || len(c.Subject) > 2048 || strings.TrimSpace(c.Subject) != c.Subject ||
		strings.ContainsRune(c.Subject, 0) || !validSHA256Digest(c.RequestDigest) {
		return operation.ErrInvalid
	}
	return nil
}

var ErrAcceptedCallerMissing = errors.New("accepted caller provenance missing or invalid")

// ReadAcceptedCallerCandidate is an internal read-only prerequisite for a
// future protected operation contract. It cannot authorize, lease or apply.
type acceptedCallerEvidence struct {
	caller    AcceptedCaller
	operation operation.Operation
	scope     WorkloadDeleteScope
}

func (r *Repository) ReadAcceptedCallerCandidate(ctx context.Context, tenantID, eventID string, kind operation.Kind) (AcceptedCaller, error) {
	e, err := r.readAcceptedCallerEvidence(ctx, tenantID, eventID, kind, false)
	return e.caller, err
}

func (r *Repository) readAcceptedCallerEvidence(ctx context.Context, tenantID, eventID string, kind operation.Kind, requirePending bool) (acceptedCallerEvidence, error) {
	if !outboxLabel(tenantID) || !outboxLabel(eventID) {
		return acceptedCallerEvidence{}, operation.ErrInvalid
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return acceptedCallerEvidence{}, err
	}
	defer tx.Rollback()
	var o operation.Operation
	var expected string
	var scope WorkloadDeleteScope
	var historicalAllocationID string
	switch kind {
	case operation.Create:
		w, err := r.readAcceptedCreateWakeup(ctx, tx, tenantID, eventID, operation.Pending)
		if err != nil {
			return acceptedCallerEvidence{}, err
		}
		o, expected = w.Acceptance.Operation, w.Acceptance.Workload.RequestDigest
		scope = WorkloadDeleteScope{ProjectID: w.Intent.ProjectID, OwnerService: w.Intent.OwnerRef.Service, OwnerResourceType: w.Intent.OwnerRef.ResourceType, OwnerResourceID: w.Intent.OwnerRef.ResourceID}
		historicalAllocationID = o.AllocationID
	case operation.Delete:
		var err error
		o, historicalAllocationID, err = readAcceptedDeleteEvent(ctx, tx, tenantID, eventID)
		if err != nil {
			return acceptedCallerEvidence{}, err
		}
	default:
		return acceptedCallerEvidence{}, operation.ErrInvalid
	}
	c, err := readAcceptedCallerTx(ctx, tx, tenantID, o.ID)
	if err != nil {
		return acceptedCallerEvidence{}, err
	}
	if kind == operation.Create {
		if c.RequestDigest != expected {
			return acceptedCallerEvidence{}, ErrAcceptedCallerMissing
		}
	} else {
		if err := tx.QueryRowContext(ctx, `SELECT project_id,owner_service,owner_resource_type,owner_resource_id FROM public.compute_workloads WHERE tenant_id=$1 AND workload_id=$2`, tenantID, o.WorkloadID).Scan(&scope.ProjectID, &scope.OwnerService, &scope.OwnerResourceType, &scope.OwnerResourceID); err != nil {
			return acceptedCallerEvidence{}, err
		}
		requestDigest, err := scopedDeleteRequestDigest(scope, o)
		if err != nil || requestDigest != c.RequestDigest {
			return acceptedCallerEvidence{}, ErrAcceptedCallerMissing
		}
		var sourceID string
		if err := tx.QueryRowContext(ctx, `SELECT payload->>'create_operation_id' FROM public.compute_outbox_events WHERE tenant_id=$1 AND event_id=$2`, tenantID, eventID).Scan(&sourceID); err != nil {
			return acceptedCallerEvidence{}, err
		}
		source, err := scanOperation(tx.QueryRowContext(ctx, "SELECT "+operationColumns+" FROM public.compute_operations WHERE tenant_id=$1 AND compute_operation_id=$2", tenantID, sourceID))
		if err != nil {
			return acceptedCallerEvidence{}, err
		}
		actual, err := DeleteOperationIntentDigest(c.RequestDigest, source)
		if err != nil || actual != o.RequestDigest {
			return acceptedCallerEvidence{}, ErrAcceptedCallerMissing
		}
	}
	if requirePending {
		if o.Status != operation.Pending {
			return acceptedCallerEvidence{}, operation.ErrStale
		}
		if kind == operation.Delete {
			if err := checkAcceptedDeleteProjection(ctx, tx, o, historicalAllocationID, false); err != nil {
				return acceptedCallerEvidence{}, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return acceptedCallerEvidence{}, err
	}
	return acceptedCallerEvidence{caller: c, operation: o, scope: scope}, nil
}

// readAcceptedCallerTx returns only the immutable recorded identity, not
// current permission or authority. Callers must bind it to expected digest.
func readAcceptedCallerTx(ctx context.Context, tx *sql.Tx, tenantID, operationID string) (AcceptedCaller, error) {
	var subject, digest sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT accepted_caller_subject,accepted_request_digest FROM public.compute_operations WHERE tenant_id=$1 AND compute_operation_id=$2`, tenantID, operationID).Scan(&subject, &digest); err != nil {
		return AcceptedCaller{}, err
	}
	c := AcceptedCaller{Subject: subject.String, RequestDigest: digest.String}
	if !subject.Valid || !digest.Valid || c == (AcceptedCaller{}) || c.validate() != nil {
		return AcceptedCaller{}, ErrAcceptedCallerMissing
	}
	return c, nil
}

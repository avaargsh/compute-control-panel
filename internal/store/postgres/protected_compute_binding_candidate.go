package postgres

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

// ProtectedComputeBindingArguments represents the approved exact eight-argument
// local comparison shape. It contains no authorization reference or credential.
type ProtectedComputeBindingArguments struct {
	ProjectID            string `json:"project_id"`
	OwnerService         string `json:"owner_service"`
	OwnerResourceType    string `json:"owner_resource_type"`
	OwnerResourceID      string `json:"owner_resource_id"`
	CallerSubject        string `json:"caller_subject"`
	OperationKind        string `json:"operation_kind"`
	RequestDigest        string `json:"request_digest"`
	OperationCorrelation string `json:"operation_correlation"`
}

// RunSelector is a durable CCP owner selector, NOT independent Runtime truth.
type AcceptedComputeBindingCandidate struct {
	TenantID    string
	RunSelector string
	Arguments   ProtectedComputeBindingArguments
}

var ErrProtectedComputeBindingDenied = errors.New("protected compute binding not established")

// ReadAcceptedComputeBindingCandidate uses the committed event and immutable
// first caller, never the retry caller or caller-supplied expected arguments.
// The directory must be independently configured with its own restricted
// login. It resolves the original subject's current project grant. This is
// a point-in-time local comparison input, not permission, a Runtime Run
// authority receipt, a Guard ActionHash, a Permit, or a lease.
// The run-owned selector does not resolve Sandbox Claims until
// a separate trusted Claim→Run authority exists.
func (r *Repository) ReadAcceptedComputeBindingCandidate(ctx context.Context, directory *Repository, tenantID, eventID string, kind operation.Kind) (AcceptedComputeBindingCandidate, error) {
	var zero AcceptedComputeBindingCandidate
	if r == nil || r.db == nil || directory == nil || directory.db == nil || ctx == nil || ctx.Err() != nil {
		return zero, ErrProtectedComputeBindingDenied
	}
	evidence, err := r.readAcceptedCallerEvidence(ctx, tenantID, eventID, kind, true)
	if err != nil {
		return zero, err
	}
	c, o, s := evidence.caller, evidence.operation, evidence.scope
	if o.Status != operation.Pending || s.OwnerService != "agent-runtime" || s.OwnerResourceType != "run" {
		return zero, ErrProtectedComputeBindingDenied
	}
	for _, v := range []string{tenantID, s.ProjectID, s.OwnerResourceID, c.Subject} {
		if !visibleActionField(v) {
			return zero, ErrProtectedComputeBindingDenied
		}
	}
	if !visibleActionField(s.OwnerService+"/"+s.OwnerResourceType+"/"+s.OwnerResourceID) || !strings.HasPrefix(c.Subject, "spiffe://") {
		return zero, ErrProtectedComputeBindingDenied
	}
	prefix := "workload-create:"
	if kind == operation.Delete {
		prefix = "workload-delete:"
	}
	if !strings.HasPrefix(o.IdempotencyKey, prefix) || !validSHA256Digest("sha256:"+strings.TrimPrefix(o.IdempotencyKey, prefix)) {
		return zero, ErrProtectedComputeBindingDenied
	}
	p, err := directory.ResolveWorkloadPrincipal(ctx, c.Subject)
	if err != nil {
		return zero, err
	}
	if p.Subject != c.Subject || p.TenantID != tenantID || p.Service != s.OwnerService {
		return zero, ErrProtectedComputeBindingDenied
	}
	for _, project := range p.ProjectIDs {
		if project == s.ProjectID {
			return AcceptedComputeBindingCandidate{TenantID: tenantID, RunSelector: s.OwnerResourceID, Arguments: ProtectedComputeBindingArguments{
				ProjectID: s.ProjectID, OwnerService: s.OwnerService, OwnerResourceType: s.OwnerResourceType, OwnerResourceID: s.OwnerResourceID,
				CallerSubject: c.Subject, OperationKind: string(o.Kind), RequestDigest: c.RequestDigest, OperationCorrelation: o.IdempotencyKey,
			}}, nil
		}
	}
	return zero, ErrProtectedComputeBindingDenied
}

func visibleActionField(value string) bool {
	if len(value) == 0 || len(value) > 512 {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < 0x21 || value[i] > 0x7e {
			return false
		}
	}
	return true
}

// ReadAcceptedComputeBindingByCorrelationCandidate selects the current
// ordinary accepted operation by its tenant-scoped immutable correlation.
// Neither operation ID, owner, caller, nor project is controlled by the
// consumer. The second read rechecks the exact correlation and event.
func (r *Repository) ReadAcceptedComputeBindingByCorrelationCandidate(ctx context.Context, directory *Repository, tenantID, correlation string, kind operation.Kind) (AcceptedComputeBindingCandidate, error) {
	var zero AcceptedComputeBindingCandidate
	if r == nil || r.db == nil || ctx == nil || ctx.Err() != nil || !outboxLabel(tenantID) {
		return zero, ErrProtectedComputeBindingDenied
	}
	prefix := "workload-create:"
	switch kind {
	case operation.Create:
	case operation.Delete:
		prefix = "workload-delete:"
	default:
		return zero, ErrProtectedComputeBindingDenied
	}
	if !strings.HasPrefix(correlation, prefix) || !validSHA256Digest("sha256:"+strings.TrimPrefix(correlation, prefix)) {
		return zero, ErrProtectedComputeBindingDenied
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT e.event_id
 FROM public.compute_operations o JOIN public.compute_outbox_events e
 ON e.tenant_id=o.tenant_id AND e.aggregate_id=o.compute_operation_id
 WHERE o.tenant_id=$1 AND o.idempotency_key=$2 AND o.operation_kind=$3
 AND e.producer=$4 AND e.aggregate_type='compute_operation' AND e.aggregate_version=1 AND e.event_type=$5 AND e.schema_version=1 LIMIT 2`, tenantID, correlation, kind, producerName, operationPendingV1)
	if err != nil {
		return zero, err
	}
	var event string
	count := 0
	for rows.Next() {
		count++
		if err := rows.Scan(&event); err != nil {
			rows.Close()
			return zero, err
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return zero, err
	}
	if count != 1 {
		return zero, ErrProtectedComputeBindingDenied
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	got, err := r.ReadAcceptedComputeBindingCandidate(ctx, directory, tenantID, event, kind)
	if err != nil {
		return zero, err
	}
	if got.TenantID != tenantID || got.Arguments.OperationCorrelation != correlation || got.Arguments.OperationKind != string(kind) {
		return zero, ErrProtectedComputeBindingDenied
	}
	return got, nil
}

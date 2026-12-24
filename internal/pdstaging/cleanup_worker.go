package pdstaging

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// CleanupWorker is an operator-configured single-owner, provider/pool scoped
// consumer of committed cleanup events. It never accepts a tenant payload,
// creates cleanup intent, or uses ordinary Workload DELETE dispatch. It must
// run with an independently provisioned control-plane journal connection and
// name-scoped cleanup ServiceAccount. The exact jobSetName comes from trusted bootstrap, not the event. No production route or deployment is
// registered by this library.
type CleanupWorker struct {
	repo             *postgres.Repository
	owner            postgres.PDIntentOwner
	cfg              Config
	worker           string
	targetResourceID string
	ttl              time.Duration
}

func NewCleanupWorker(repo *postgres.Repository, owner postgres.PDIntentOwner, cfg Config, worker, jobSetName string, ttl time.Duration) (*CleanupWorker, error) {
	if repo == nil || !cfg.valid() || cfg.TenantID != owner.TenantID || cfg.ProjectID != owner.ProjectID ||
		!operation.ValidLeaseTTL(ttl) || strings.Contains(jobSetName, "/") || strings.Contains(cfg.Namespace, "/") {
		return nil, ErrInvalidStagingConfig
	}
	for _, label := range []string{owner.TenantID, owner.ProjectID, owner.Service, owner.ResourceType, owner.ResourceID, worker, cfg.ProviderID, cfg.PoolID, jobSetName} {
		if label == "" || label != strings.TrimSpace(label) || len(label) > 256 {
			return nil, ErrInvalidStagingConfig
		}
	}
	return &CleanupWorker{repo: repo, owner: owner, cfg: cfg, worker: worker, targetResourceID: cfg.Namespace + "/" + jobSetName, ttl: ttl}, nil
}

// ReconcileEvent is also the broker wakeup entry. PENDING runs the existing
// current-source fenced effect only; ACK leaves IN_FLIGHT until an eligible
// sweep independently inspects. An active lease cannot be stolen. UNKNOWN
// or an expired lease only uses Inspect, even after source revocation changes.
// No effect is inferred from missing tombstones or controller availability.
func (w *CleanupWorker) ReconcileEvent(ctx context.Context, eventID string) (operation.Operation, error) {
	if w == nil || w.repo == nil {
		return operation.Operation{}, ErrInvalidStagingConfig
	}
	ctx, cancel := context.WithTimeout(ctx, w.ttl)
	defer cancel()
	s, err := w.repo.GetAcceptedPDCleanupEvent(ctx, w.owner, eventID)
	if err != nil {
		return operation.Operation{}, fmt.Errorf("resolve accepted cleanup: %w", err)
	}
	plan, req, err := cleanupPlanAndRequest(s, w.owner, w.cfg)
	if err != nil {
		return operation.Operation{}, err
	}
	o := s.Operation
	if o.TargetResourceID != w.targetResourceID {
		return operation.Operation{}, ErrPDStagingScopeDrift
	}
	switch o.Status {
	case operation.Pending:
		claimed, err := w.repo.ClaimPDCleanupOperation(ctx, w.owner, s.Promotion.IntentID, o.Version, w.worker, w.ttl)
		if err != nil {
			return operation.Operation{}, fmt.Errorf("claim cleanup: %w", err)
		}
		started, err := w.repo.StartPDCleanupOperation(ctx, w.owner, s.Promotion.IntentID, claimed.Operation.Version, w.worker, claimed.Operation.FenceToken)
		if err != nil {
			return operation.Operation{}, fmt.Errorf("start cleanup: %w", err)
		}
		result, err := CleanupInertPDJobSet(ctx, w.repo, w.owner, s.Promotion.IntentID, started.Operation.Version, w.worker, started.Operation.FenceToken, w.cfg)
		if err != nil {
			return result.Operation, fmt.Errorf("apply fenced cleanup: %w", err)
		}
		return result.Operation, nil
	case operation.Leased, operation.InFlight, operation.Reconciling:
		o, err = w.repo.ExpireOperationLease(ctx, o.TenantID, o.ID, o.Version)
		if err != nil {
			return operation.Operation{}, err
		}
	case operation.Unknown:
		// Inspect only.
	default:
		return o, nil
	}

	lease, err := w.repo.BeginOperationReconciliation(ctx, o.TenantID, o.ID, o.Version, "", 0, w.worker, w.ttl)
	if err != nil {
		return operation.Operation{}, err
	}
	adapter, err := openCleanupAdapter(ctx, w.cfg, plan)
	if err != nil {
		return operation.Operation{}, err
	}
	defer adapter.Close()
	obs, err := adapter.Inspect(ctx, req)
	if err != nil {
		return operation.Operation{}, err
	}
	// The PD adapter can report absence, exact foreground deletion in progress,
	// or conflict. No synthetic NOT_APPLIED_FINAL can grant a new Apply.
	switch obs.Result {
	case operation.TargetAbsent, operation.OperationInProgress, operation.ObservationConflict:
	default:
		return operation.Operation{}, operation.ErrObservation
	}
	return w.repo.ReconcileOperation(ctx, o.TenantID, o.ID, lease.Version, w.worker, lease.FenceToken,
		postgres.InspectionEvidence{
			ObservationID: "pd-cleanup-inspect-" + rand.Text(), EventID: "pd-cleanup-reconcile-" + rand.Text(),
			CorrelationID: eventID, Source: "kubernetes-jobset", AdapterVersion: "pd-jobset-v1alpha2", Observation: obs,
		})
}

// CleanupWakeupResult is one independently handled durable event.
type CleanupWakeupResult struct {
	EventID   string
	Operation operation.Operation
	Err       error
}

// SweepPage makes bounded progress independently of broker delivery. Advance
// the cursor past handled candidates even on per-event errors, then rewind
// after a short page to revisit eligible failures and newly accepted events.
func (w *CleanupWorker) SweepPage(ctx context.Context, afterEventID string, limit int) ([]CleanupWakeupResult, error) {
	if w == nil || w.repo == nil {
		return nil, ErrInvalidStagingConfig
	}
	ids, err := w.repo.ListAcceptedPDCleanupWakeups(ctx, w.owner, w.cfg.ProviderID, w.cfg.PoolID, w.targetResourceID, afterEventID, limit)
	if err != nil {
		return nil, err
	}
	results := make([]CleanupWakeupResult, 0, len(ids))
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return results, err
		}
		o, err := w.ReconcileEvent(ctx, id)
		results = append(results, CleanupWakeupResult{EventID: id, Operation: o, Err: err})
	}
	return results, ctx.Err()
}

// RunSweep schedules non-overlapping bounded pages until cancellation. Report
// is required, including for failed/empty pages; no tight retry loop or implicit
// tenant discovery. A successful ACK remains leased until a subsequent scan
// after expiry, with independent Inspect as the only recovery action.
func (w *CleanupWorker) RunSweep(ctx context.Context, pageSize int, pageTimeout, interval time.Duration, report func([]CleanupWakeupResult, error)) error {
	if w == nil || w.repo == nil || report == nil || pageSize < 1 || pageSize > 100 ||
		pageTimeout < time.Millisecond || pageTimeout > w.ttl || interval < time.Millisecond || interval > 24*time.Hour {
		return ErrInvalidStagingConfig
	}
	cursor := ""
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		pageCtx, cancel := context.WithTimeout(ctx, pageTimeout)
		results, err := w.SweepPage(pageCtx, cursor, pageSize)
		cancel()
		if len(results) != 0 {
			cursor = results[len(results)-1].EventID
		}
		if err == nil && len(results) < pageSize {
			cursor = ""
		}
		report(results, err)
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

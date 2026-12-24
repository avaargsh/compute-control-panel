package recovery

import (
	"context"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

// NativeBatchSweep uses the existing bounded keyset sweep discipline. There
// is no broker dependency, second queue or implicit tenant discovery.
type NativeBatchSweepConfig struct {
	Owner                           string
	LeaseTTL, PageTimeout, Interval time.Duration
	PageSize                        int
}

type NativeBatchSweepResult struct {
	EventID   string
	Operation operation.Operation
	Err       error
}

func (d *NativeBatchDispatcher) SweepNativePage(ctx context.Context, after string, owner string, ttl time.Duration, limit int) ([]NativeBatchSweepResult, error) {
	if d == nil || !validLabel(owner) || !operation.ValidLeaseTTL(ttl) || limit < 1 || limit > 100 {
		return nil, ErrInvalidConfiguration
	}
	items, err := d.repo.ListNativeBatchWakeups(ctx, d.grant, after, limit)
	if err != nil {
		return nil, err
	}
	results := make([]NativeBatchSweepResult, 0, len(items))
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return results, err
		}
		var got operation.Operation
		if item.Status == operation.Pending {
			got, err = d.Dispatch(ctx, item.EventID, item.Kind, owner, ttl)
		} else {
			got, err = d.Recover(ctx, item.EventID, item.Kind, owner, ttl)
		}
		results = append(results, NativeBatchSweepResult{EventID: item.EventID, Operation: got, Err: err})
	}
	return results, nil
}

// RunNativeSweep waits after each completed page. A blocked event cannot
// starve later events, and a failed page resumes from the last handled ID.
// Report receives sanitized event outcomes from the composition owner.
func (d *NativeBatchDispatcher) RunNativeSweep(ctx context.Context, cfg NativeBatchSweepConfig, report func([]NativeBatchSweepResult, error)) error {
	if d == nil || report == nil || !validLabel(cfg.Owner) || !operation.ValidLeaseTTL(cfg.LeaseTTL) || cfg.PageTimeout < time.Millisecond || cfg.PageTimeout > cfg.LeaseTTL || cfg.Interval < time.Millisecond || cfg.Interval > 24*time.Hour || cfg.PageSize < 1 || cfg.PageSize > 100 {
		return ErrInvalidConfiguration
	}
	cursor := ""
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		pageCtx, cancel := context.WithTimeout(ctx, cfg.PageTimeout)
		results, err := d.SweepNativePage(pageCtx, cursor, cfg.Owner, cfg.LeaseTTL, cfg.PageSize)
		cancel()
		if len(results) > 0 {
			cursor = results[len(results)-1].EventID
		}
		if err == nil && len(results) < cfg.PageSize {
			cursor = ""
		}
		report(results, err)
		timer := time.NewTimer(cfg.Interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

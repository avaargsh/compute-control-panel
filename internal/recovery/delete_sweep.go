package recovery

import (
	"context"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

// DeleteSweepConfig is fixed by trusted worker bootstrap, never a broker
// payload or an HTTP caller. A page's total time budget cannot exceed the
// operation lease TTL. One page runs at a time for this tenant.
type DeleteSweepConfig struct {
	TenantID    string
	Owner       string
	LeaseTTL    time.Duration
	PageTimeout time.Duration
	Interval    time.Duration
	PageSize    int
}

// RunSweep starts immediately, then waits Interval after each completed page
// (including failures and empty pages). It rotates across bounded keyset pages
// and rewinds only after reaching the end. No event is retried in a tight loop.
// A failed query keeps the cursor; a partial page advances past handled
// candidates and the next pass revisits them. PostgreSQL remains authoritative
// across process restarts and concurrent runners.
//
// Report is required to surface per-event and page errors. It is called
// synchronously by the trusted caller and must return promptly; adapters and
// database calls must honor context cancellation. Cancellation stops scheduling
// and is returned to the caller. No broker subscription or tenant discovery
// is implicit, and this runner cannot attest physical resource release.
func (d *DeleteDispatcher) RunSweep(ctx context.Context, cfg DeleteSweepConfig, report func([]DeleteWakeupResult, error)) error {
	if d == nil || d.repo == nil || report == nil ||
		!validLabel(cfg.TenantID) || !validLabel(cfg.Owner) || !operation.ValidLeaseTTL(cfg.LeaseTTL) ||
		cfg.PageTimeout < time.Millisecond || cfg.PageTimeout > cfg.LeaseTTL ||
		cfg.Interval < time.Millisecond || cfg.Interval > 24*time.Hour ||
		cfg.PageSize < 1 || cfg.PageSize > 100 {
		return ErrInvalidConfiguration
	}
	cursor := ""
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		pageCtx, cancel := context.WithTimeout(ctx, cfg.PageTimeout)
		results, err := d.SweepPage(pageCtx, cfg.TenantID, cursor, cfg.Owner, cfg.LeaseTTL, cfg.PageSize)
		cancel()
		if len(results) != 0 {
			cursor = results[len(results)-1].EventID
		}
		if err == nil && len(results) < cfg.PageSize {
			cursor = ""
		}
		report(results, err)

		// Delay after completion rather than accumulating ticks while a slow
		// provider or unavailable database occupies a page.
		timer := time.NewTimer(cfg.Interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

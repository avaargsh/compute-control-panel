package hostidentity

import (
	"context"
	"time"
)

// acquire is cancellable, unlike waiting on sync.Mutex.Lock. Refresh's
// timeout includes this wait; effects continue to reject contention.
func (r *HostRevocationRuntime) acquire(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case r.gate <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (r *HostRevocationRuntime) release() { <-r.gate }

// Ready reports a point-in-time, locally usable CRL observation, not
// credential-specific authorization or a distributed transaction guarantee.
func (r *HostRevocationRuntime) Ready() bool {
	if r == nil || r.life == nil || r.life.Err() != nil || r.refreshing.Load() || r.clock == nil {
		return false
	}
	state := r.current.Load()
	now := r.clock()
	return state != nil && !now.Before(state.checkedAt) && now.Sub(state.checkedAt) < r.maxAge &&
		state.store.ValidateCurrent(now) == nil && r.current.Load() == state &&
		r.life.Err() == nil && !r.refreshing.Load()
}

// Running describes the local scheduler, not process or database liveness.
func (r *HostRevocationRuntime) Running() bool {
	return r != nil && r.life != nil && r.life.Err() == nil && r.running.Load()
}

// Run owns one synchronous refresh loop. It refreshes immediately and on
// ticks; failed attempts leave admission closed and are retried. Cancellation
// permanently closes this runtime, including manually initiated refreshes.
// The caller must provide and supervise the lifecycle context.
func (r *HostRevocationRuntime) Run(ctx context.Context, interval, attempt time.Duration) error {
	if !r.validSchedule(ctx, interval, attempt) {
		return ErrHostCredential
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	return r.runRefreshLoop(ctx, interval, attempt, ticker.C, nil)
}

func (r *HostRevocationRuntime) validSchedule(ctx context.Context, interval, attempt time.Duration) bool {
	return r != nil && r.life != nil && r.life.Err() == nil && ctx != nil && ctx.Err() == nil &&
		interval > 0 && attempt > 0 && interval < r.maxAge && attempt < r.maxAge-interval
}

// results is used only by deterministic in-package lifecycle tests. No
// observer callback executes in the production refresh critical section.
func (r *HostRevocationRuntime) runRefreshLoop(ctx context.Context, interval, attempt time.Duration, ticks <-chan time.Time, results chan<- error) error {
	if !r.validSchedule(ctx, interval, attempt) || ticks == nil || !r.running.CompareAndSwap(false, true) {
		return ErrHostCredential
	}
	defer r.running.Store(false)
	defer r.stopAdmission()
	stop := context.AfterFunc(ctx, r.stopAdmission)
	defer stop()
	for {
		if ctx.Err() != nil || r.life.Err() != nil {
			return nil
		}
		attemptCtx, cancel := context.WithTimeout(ctx, attempt)
		err := r.Refresh(attemptCtx)
		cancel()
		if results != nil {
			select {
			case results <- err:
			case <-ctx.Done():
				return nil
			case <-r.life.Done():
				return nil
			}
		}
		select {
		case _, ok := <-ticks:
			if !ok {
				return nil
			}
		case <-ctx.Done():
			return nil
		case <-r.life.Done():
			return nil
		}
	}
}

func (r *HostRevocationRuntime) stopAdmission() {
	r.stop()
	r.current.Store(nil)
}

// Close permanently closes local admission, cancels refresh and effect
// contexts, and waits for the shared execution gate within ctx. A timeout
// means drain was not confirmed; cancellation cannot undo external commits.
// Even if a dependency ignores cancellation, readiness never reopens.
func (r *HostRevocationRuntime) Close(ctx context.Context) error {
	if r == nil || r.life == nil || r.stop == nil || ctx == nil {
		return ErrHostCredential
	}
	r.stopAdmission()
	if !r.acquire(ctx) {
		return ctx.Err()
	}
	defer r.release()
	r.current.Store(nil)
	return nil
}

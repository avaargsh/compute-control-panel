package hostidentity

import (
	"context"
	"crypto/x509"
)

// ExecuteHostCredentialEffect re-verifies the actual credential against the
// exact request anchor and serializes one synchronous effect with local CRL
// refresh. It never accepts an anchor as a substitute for a credential.
// Contended operations fail closed instead of waiting on an old authorization.
//
// The callback must honor cancellation, complete all protected work before
// returning, and must not reenter Refresh. The freshness budget limits its
// context, not an external transaction. A remote authority may advance before
// this process observes it; this is not a distributed lease or commit fence.
// Return the callback outcome unchanged: cancellation after a durable commit
// must not be misreported as a definite rejection.
func (r *HostRevocationRuntime) ExecuteHostCredentialEffect(
	ctx context.Context, expected HostRevocationCheckpointAnchor, chain [][]byte,
	roots *x509.CertPool, trustDomain string,
	effect func(context.Context, string, HostRevocationCheckpointAnchor) error,
) error {
	if r == nil || ctx == nil || ctx.Err() != nil || effect == nil ||
		expected.Revision <= 0 || expected.Digest == ([32]byte{}) || r.clock == nil {
		return ErrHostCredential
	}
	if r.life == nil || r.life.Err() != nil || r.refreshing.Load() {
		return ErrHostCredential
	}
	select {
	case r.gate <- struct{}{}:
		defer r.release()
	default:
		return ErrHostRevocationCheckpointAuthority
	}

	state := r.current.Load()
	if state == nil || state.checkpoint.Anchor != expected {
		return ErrHostRevocationCheckpointConflict
	}
	subject, observed, err := r.VerifyHostCredential(chain, roots, trustDomain)
	if err != nil {
		return err
	}
	if observed != expected || ctx.Err() != nil {
		return ErrHostCredential
	}
	now := r.clock()
	remaining := r.maxAge - now.Sub(state.checkedAt)
	if now.Before(state.checkedAt) || remaining <= 0 || state.store.ValidateCurrent(now) != nil {
		return ErrHostCredential
	}
	// Bound the effect by the earlier of the observation budget and the
	// currently published CRLs' expiry. The callback must enforce its own
	// transactional and certificate-lifetime requirements.
	snapshot := state.store.current.Load()
	if snapshot == nil {
		return ErrHostCredential
	}
	for _, list := range snapshot.lists {
		if until := list.NextUpdate.Sub(now); until < remaining {
			remaining = until
		}
	}
	if remaining <= 0 {
		return ErrHostCredential
	}
	effectCtx, cancel := context.WithTimeout(ctx, remaining)
	defer cancel()
	stop := context.AfterFunc(r.life, cancel)
	defer stop()
	if effectCtx.Err() != nil || r.life.Err() != nil || r.refreshing.Load() || r.current.Load() != state {
		return ErrHostCredential
	}
	return effect(effectCtx, subject, observed)
}

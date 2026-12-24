package hostidentity

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"sync/atomic"
	"time"
)

type hostRevocationRuntimeState struct {
	checkpoint HostRevocationCheckpoint
	store      *HostCredentialRevocationListStore
	checkedAt  time.Time
}

// HostRevocationRuntime exposes a read-only, fail-closed verifier. Its
// process-local high-water mark survives failed refreshes, not process restart.
// Verification is point-in-time only: it does not fence subsequent effects.
// The clock and external trust sources must be independently configured and
// safe for concurrent use. The sources must honor context cancellation.
type HostRevocationRuntime struct {
	gate       chan struct{}
	life       context.Context
	stop       context.CancelFunc
	refreshing atomic.Bool
	running    atomic.Bool
	reader     HostRevocationCheckpointReader
	source     HostRevocationSignedAnchorSource
	key        ed25519.PublicKey
	scope      string
	issuers    []*x509.Certificate
	maxAge     time.Duration
	clock      func() time.Time
	last       *hostRevocationRuntimeState
	current    atomic.Pointer[hostRevocationRuntimeState]
}

// NewHostRevocationRuntime constructs an initially unavailable verifier.
// maxAge is an explicit local freshness budget, not a distributed lease.
func NewHostRevocationRuntime(reader HostRevocationCheckpointReader, source HostRevocationSignedAnchorSource, key ed25519.PublicKey, scope string, issuers []*x509.Certificate, maxAge time.Duration, clock func() time.Time) (*HostRevocationRuntime, error) {
	if reader == nil || source == nil || len(key) != ed25519.PublicKeySize ||
		!hostRevocationAnchorScope.MatchString(scope) || maxAge <= 0 || clock == nil {
		return nil, ErrHostCredential
	}
	copied, err := parseHostCredentialRevocationIssuers(issuers)
	if err != nil {
		return nil, err
	}
	life, stop := context.WithCancel(context.Background())
	return &HostRevocationRuntime{
		gate: make(chan struct{}, 1), life: life, stop: stop,
		reader: reader, source: source, key: append(ed25519.PublicKey(nil), key...),
		scope: scope, issuers: copied, maxAge: maxAge, clock: clock,
	}, nil
}

// Refresh serializes refresh attempts and disables authorization before
// observing either remote source. It never writes to either database.
// Two independent challenges bracket the primary read. A failed refresh
// keeps the last validated checkpoint as a rollback constraint, not as
// an authorization fallback.
func (r *HostRevocationRuntime) Refresh(ctx context.Context) error {
	if r == nil || r.life == nil || r.life.Err() != nil || r.clock == nil {
		return ErrHostCredential
	}
	if !r.refreshing.CompareAndSwap(false, true) {
		return ErrHostRevocationCheckpointAuthority
	}
	defer r.refreshing.Store(false)
	r.current.Store(nil)
	if ctx == nil || ctx.Err() != nil {
		return ErrHostCredential
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stop := context.AfterFunc(r.life, cancel)
	defer stop()
	if r.life.Err() != nil || !r.acquire(ctx) {
		return ErrHostRevocationCheckpointAuthority
	}
	defer r.release()
	if ctx.Err() != nil || r.life.Err() != nil {
		return ErrHostRevocationCheckpointAuthority
	}
	start := r.clock()
	if start.IsZero() || (r.last != nil && start.Before(r.last.checkedAt)) {
		return ErrHostCredential
	}
	anchor, err := r.readAnchor(ctx)
	if err != nil {
		return err
	}
	value, err := r.reader.Load(ctx)
	if err != nil || ctx.Err() != nil {
		return ErrHostRevocationCheckpointAuthority
	}
	if value.Anchor != anchor {
		return ErrHostRevocationCheckpointConflict
	}
	der, digest, err := canonicalHostRevocationBundle(value.DER)
	if err != nil || digest != anchor.Digest {
		return ErrHostCredential
	}
	if r.last != nil {
		old := r.last.checkpoint.Anchor
		if anchor.Revision < old.Revision ||
			(anchor.Revision == old.Revision && anchor.Digest != old.Digest) ||
			(anchor.Revision > old.Revision && anchor.Digest == old.Digest) {
			return ErrHostRevocationCheckpointConflict
		}
	}
	confirmed, err := r.readAnchor(ctx)
	if err != nil {
		return err
	}
	if confirmed != anchor {
		return ErrHostRevocationCheckpointConflict
	}
	now := r.clock()
	if now.Before(start) || now.Sub(start) >= r.maxAge || ctx.Err() != nil {
		return ErrHostRevocationCheckpointAuthority
	}
	var store *HostCredentialRevocationListStore
	if r.last == nil {
		store, err = NewHostCredentialRevocationListStore(der, r.issuers, now)
	} else {
		store, err = NewHostCredentialRevocationListStoreFromCheckpoint(der, r.last.checkpoint.DER, r.issuers, now)
	}
	if err != nil {
		return err
	}
	end := r.clock()
	if end.Before(now) || end.Sub(start) >= r.maxAge || ctx.Err() != nil || r.life.Err() != nil || store.ValidateCurrent(end) != nil {
		return ErrHostCredential
	}
	state := &hostRevocationRuntimeState{
		checkpoint: HostRevocationCheckpoint{Anchor: anchor, DER: der},
		store:      store,
		checkedAt:  start,
	}
	r.last = state
	r.current.Store(state)
	if r.life.Err() != nil {
		r.current.Store(nil)
		return ErrHostCredential
	}
	return nil
}

func (r *HostRevocationRuntime) readAnchor(ctx context.Context) (HostRevocationCheckpointAnchor, error) {
	var zero HostRevocationCheckpointAnchor
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil || nonce == ([32]byte{}) {
		return zero, ErrHostRevocationCheckpointAuthority
	}
	proof, err := r.source.ReadAnchor(ctx, r.scope, nonce)
	if err != nil || ctx.Err() != nil {
		return zero, ErrHostRevocationCheckpointAuthority
	}
	message, err := hostRevocationAnchorMessage(r.scope, nonce, proof.Anchor)
	if err != nil || !ed25519.Verify(r.key, message, proof.Signature[:]) {
		return zero, ErrHostCredential
	}
	return proof.Anchor, nil
}

// VerifyHostCredential returns the exact revision/digest observed by this
// verification. It denies stale or unavailable state and detects replacement
// during verification; a caller must not treat the result as an effect lease.
func (r *HostRevocationRuntime) VerifyHostCredential(chain [][]byte, roots *x509.CertPool, trustDomain string) (string, HostRevocationCheckpointAnchor, error) {
	var zero HostRevocationCheckpointAnchor
	if r == nil || r.clock == nil || r.life == nil || r.life.Err() != nil || r.refreshing.Load() {
		return "", zero, ErrHostCredential
	}
	state := r.current.Load()
	now := r.clock()
	if state == nil || now.Before(state.checkedAt) || now.Sub(state.checkedAt) >= r.maxAge {
		return "", zero, ErrHostCredential
	}
	subject, err := state.store.VerifyHostCredential(chain, roots, trustDomain, now)
	if err != nil {
		return "", zero, err
	}
	end := r.clock()
	if end.Before(now) || end.Sub(state.checkedAt) >= r.maxAge ||
		state.store.ValidateCurrent(end) != nil || r.current.Load() != state || r.life.Err() != nil || r.refreshing.Load() {
		return "", zero, ErrHostCredential
	}
	return subject, state.checkpoint.Anchor, nil
}

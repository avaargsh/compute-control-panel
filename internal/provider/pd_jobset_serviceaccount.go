package provider

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// NewServiceAccountPDJobSetAdapter is the in-cluster bootstrap for the
// deliberately inert JobSet CREATE adapter. It reuses the existing pinned
// Kubernetes CA/rotating ServiceAccount token client and the independently
// attested least-privilege PostgreSQL Kueue UID binding login. A missing,
// unreachable or overprivileged database connection fails before any
// Kubernetes side effect, with NO memory-store fallback.
//
// The caller must load PDJobSetPlan from the immutable, authorized PD Intent
// and bind the Provider identity and current Workload generation independently.
// This constructor does NOT authenticate the plan's source, issue an
// activation permit, or prove Kubernetes RBAC itself. The staging ServiceAccount
// must have only CREATE/GET on namespaced jobsets.jobset.x-k8s.io and no PATCH,
// UPDATE or DELETE. Its inability to remove AdmissionGatedBy is tested with
// an actual JobSet/Kueue controller in the disposable Kind acceptance.
//
// The JobSet stays suspended/admission-gated until a separately authorized
// activator removes the gate after current, revocable policy verification.
// Neither construction nor Apply is GPU READY, Driver Prepare, usage, release,
// or cost FINAL evidence.
func NewServiceAccountPDJobSetAdapter(
	apiURL, caPath, tokenPath, namespace, localQueue, bindingDSN string,
	plan PDJobSetPlan,
) (*PDJobSetAdapter, error) {
	if !validKubeName(namespace) || !validKubeName(localQueue) ||
		!validPDJobSetPlan(plan) {
		return nil, ErrInvalidRequest
	}
	wire, err := NewServiceAccountKueueJobAdapter(
		apiURL, caPath, tokenPath, namespace, bindingDSN,
	)
	if err != nil {
		return nil, err
	}
	return &PDJobSetAdapter{
		wire:       wire,
		localQueue: localQueue,
		plan:       plan,
	}, nil
}

// NewServiceAccountPDJobSetDeleteAdapter is the production bootstrap for a
// separately authorized, delete-only JobSet cleanup identity. Its token must
// belong to a dedicated ServiceAccount with GET/DELETE scoped to the exact
// JobSet name; it must not reuse the staging ServiceAccount. The same durable
// PostgreSQL binding journal used by CREATE is mandatory for UID pin lookup
// and monotonic DELETE tombstones.
func NewServiceAccountPDJobSetDeleteAdapter(
	apiURL, caPath, tokenPath, namespace, localQueue, bindingDSN string,
	plan PDJobSetPlan,
) (*PDJobSetAdapter, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return OpenServiceAccountPDJobSetDeleteAdapter(ctx, apiURL, caPath, tokenPath, namespace, localQueue, bindingDSN, plan)
}

// OpenServiceAccountPDJobSetDeleteAdapter uses the caller's lease/page context
// for durable binding startup. Call Close after each bounded Apply or Inspect;
// the adapter owns its database pool and idle HTTP transport.
func OpenServiceAccountPDJobSetDeleteAdapter(
	ctx context.Context, apiURL, caPath, tokenPath, namespace, localQueue, bindingDSN string,
	plan PDJobSetPlan,
) (*PDJobSetAdapter, error) {
	if ctx == nil || !validKubeName(namespace) || !validKubeName(localQueue) || !validPDJobSetPlan(plan) {
		return nil, ErrInvalidRequest
	}
	if _, err := NewKubernetesObservationReader(apiURL, &http.Client{Timeout: 15 * time.Second}); err != nil {
		return nil, err
	}
	store, db, err := OpenDurablePostgresKueueJobBindingStore(ctx, bindingDSN)
	if err != nil {
		return nil, err
	}
	client, closeIdle, err := newServiceAccountHTTPClient(caPath, tokenPath)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	adapter, err := NewPDJobSetDeleteAdapterWithBindings(apiURL, namespace, localQueue, client, store, plan)
	if err != nil {
		closeIdle()
		_ = db.Close()
		return nil, err
	}
	var once sync.Once
	adapter.closeOwned = func() {
		once.Do(func() {
			closeIdle()
			_ = db.Close()
		})
	}
	return adapter, nil
}

// NewServiceAccountPDJobSetAdapterWithBindings is the explicit test/integration
// entrypoint for a caller-owned binding store and a projected ServiceAccount.
// It does not attest the database login; unlike the production constructor,
// a memory store is possible. This MUST NOT be used for a real in-cluster
// operation worker. The disposable Kind Pod uses it to test the exact writer
// against Kubernetes API defaulting and JobSet/Kueue controllers.
func NewServiceAccountPDJobSetAdapterWithBindings(
	apiURL, caPath, tokenPath, namespace, localQueue string,
	bindings KueueJobBindingStore, plan PDJobSetPlan,
) (*PDJobSetAdapter, error) {
	if !validKubeName(namespace) || !validKubeName(localQueue) ||
		!validPDJobSetPlan(plan) || bindings == nil {
		return nil, ErrInvalidRequest
	}
	client, closeIdle, err := newServiceAccountHTTPClient(caPath, tokenPath)
	if err != nil {
		return nil, err
	}
	adapter, err := NewPDJobSetAdapterWithBindings(apiURL, namespace, localQueue, client, bindings, plan)
	if err != nil {
		closeIdle()
		return nil, err
	}
	return adapter, nil
}

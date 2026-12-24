package postgres

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/identity"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

var ErrQuotaBindingUnavailable = errors.New("compute quota binding unavailable")

// QuotaBindingScope must originate from a server-classified intent and the
// exact selected pool/provider, never from an untrusted client route pin.
type QuotaBindingScope struct {
	Tenant, Project, Pool, Provider, WorkloadClass string
}

// QuotaBindingSnapshot is a point-in-time policy mapping, not a permission,
// reservation, Provider health observation or admission decision.
type QuotaBindingSnapshot struct {
	Scope                                          QuotaBindingScope
	PolicyRevision, ProjectVersion, PoolRevision   int64
	PoolVersion, ProviderVersion, TopologyRevision int64
	ClusterScope, ClusterUID                       string
	Pin                                            provider.KueueQueueRoutePin
	ObservedAt, ExpiresAt                          time.Time
}

// ReadQuotaBindingCandidate is unmounted. db must be an independently
// provisioned execute-only service connection. principal must already have
// been authenticated. No raw-table, administrator or inventory-grant fallback.
// A later effectful caller would need fresh authorization and revalidation.
func ReadQuotaBindingCandidate(ctx context.Context, db *sql.DB, principal identity.WorkloadPrincipal, scope QuotaBindingScope) (QuotaBindingSnapshot, error) {
	deny := func() (QuotaBindingSnapshot, error) { return QuotaBindingSnapshot{}, ErrQuotaBindingUnavailable }
	if ctx == nil || ctx.Err() != nil || db == nil || principal.TenantID != scope.Tenant ||
		!strings.HasPrefix(principal.Subject, "spiffe://") || principal.Subject != strings.TrimSpace(principal.Subject) ||
		principal.Service == "" || !slices.Contains(principal.ProjectIDs, scope.Project) {
		return deny()
	}
	for _, key := range []string{scope.Tenant, scope.Project, scope.Pool, scope.Provider, scope.WorkloadClass} {
		if !providerRegistryLabel(key) {
			return deny()
		}
	}
	rows, err := db.QueryContext(ctx, `
		SELECT policy_revision,project_version,pool_revision,pool_version,provider_version,topology_revision,
		       cluster_scope,cluster_uid,cluster_namespace_uid,namespace_name,namespace_uid,
		       local_queue_name,local_queue_uid,cluster_queue_name,cluster_queue_uid,
		       flavor_name,flavor_uid,observed_at,expires_at,service_name
		FROM public.compute_quota_binding_route($1,$2,$3,$4,$5,$6)
	`, principal.Subject, scope.Tenant, scope.Project, scope.Pool, scope.Provider, scope.WorkloadClass)
	if err != nil {
		return deny()
	}
	defer rows.Close()
	if !rows.Next() {
		return deny()
	}
	got := QuotaBindingSnapshot{Scope: scope}
	var service string
	if err := rows.Scan(&got.PolicyRevision, &got.ProjectVersion, &got.PoolRevision, &got.PoolVersion,
		&got.ProviderVersion, &got.TopologyRevision, &got.ClusterScope, &got.ClusterUID,
		&got.Pin.ClusterNamespaceUID, &got.Pin.Namespace, &got.Pin.NamespaceUID,
		&got.Pin.LocalQueueName, &got.Pin.LocalQueueUID, &got.Pin.ClusterQueueName, &got.Pin.ClusterQueueUID,
		&got.Pin.FlavorName, &got.Pin.FlavorUID, &got.ObservedAt, &got.ExpiresAt, &service); err != nil {
		return deny()
	}
	if rows.Next() || rows.Err() != nil || ctx.Err() != nil || service != principal.Service ||
		got.PolicyRevision <= 0 || got.ProjectVersion <= 0 || got.PoolRevision <= 0 ||
		got.PoolVersion <= 0 || got.ProviderVersion <= 0 || got.TopologyRevision <= 0 ||
		!providerRegistryLabel(got.ClusterScope) || !providerRegistryLabel(got.ClusterUID) ||
		got.ObservedAt.IsZero() || !got.ObservedAt.Before(got.ExpiresAt) {
		return deny()
	}
	got.ObservedAt, got.ExpiresAt = got.ObservedAt.UTC(), got.ExpiresAt.UTC()
	return got, nil
}

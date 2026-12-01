package postgres

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/identity"
)

// PoolGrantSnapshot is only the independently authorized database portion of
// a Pool authority. It cannot verify signed inventory or Host Liveness.
type PoolGrantSnapshot struct {
	GrantID, ClusterScope                        string
	ProjectVersion, PoolVersion, ProviderVersion int64
	Fence                                        pd.InventoryRevisionFence
	ObservedAt, ExpiresAt                        time.Time
}

var ErrPoolGrantDenied = errors.New("compute pool grant denied")

type poolGrantQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// PoolGrantReader must use a dedicated, execute-only service connection.
// It has no administrator or raw-table fallback. The candidate is unmounted.
type PoolGrantReader struct {
	db poolGrantQuery
}

func NewPoolGrantReader(db *sql.DB) (*PoolGrantReader, error) {
	if db == nil {
		return nil, ErrPoolGrantDenied
	}
	return &PoolGrantReader{db: db}, nil
}

// Read uses an authenticated directory principal, not request-provided claims.
// It rechecks the subject, service, project, Pool, Provider and full PD scope
// in one statement and rejects missing, ambiguous or invalid results.
func (r *PoolGrantReader) Read(ctx context.Context, principal identity.WorkloadPrincipal, binding pd.InventoryPoolBinding) (PoolGrantSnapshot, error) {
	deny := func() (PoolGrantSnapshot, error) { return PoolGrantSnapshot{}, ErrPoolGrantDenied }
	if r == nil || r.db == nil || ctx == nil || ctx.Err() != nil || !binding.Valid() ||
		principal.TenantID != binding.Scope.Tenant || !strings.HasPrefix(principal.Subject, "spiffe://") ||
		principal.Subject != strings.TrimSpace(principal.Subject) || principal.Service == "" ||
		!slices.Contains(principal.ProjectIDs, binding.Scope.Project) {
		return deny()
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT grant_id,project_version,pool_version,provider_version,pool_revision,topology_revision,
		       cluster_scope,observed_at,expires_at,service_name
		FROM public.compute_pool_read_authority($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
	`, principal.Subject, binding.Scope.Tenant, binding.Scope.Project, binding.Scope.Pool,
		binding.ProviderID, binding.ClusterUID, binding.Scope.Model, binding.Scope.GPU, binding.Scope.Shape, binding.Scope.Fabric)
	if err != nil {
		return deny()
	}
	defer rows.Close()
	if !rows.Next() {
		return deny()
	}
	var got PoolGrantSnapshot
	var poolRevision, topologyRevision int64
	var service string
	if err := rows.Scan(&got.GrantID, &got.ProjectVersion, &got.PoolVersion, &got.ProviderVersion,
		&poolRevision, &topologyRevision, &got.ClusterScope, &got.ObservedAt, &got.ExpiresAt, &service); err != nil {
		return deny()
	}
	if rows.Next() || rows.Err() != nil || ctx.Err() != nil || service != principal.Service ||
		!providerRegistryLabel(got.GrantID) || !providerRegistryLabel(got.ClusterScope) ||
		got.ProjectVersion <= 0 || got.PoolVersion <= 0 || got.ProviderVersion <= 0 ||
		poolRevision <= 0 || topologyRevision <= 0 || got.ObservedAt.IsZero() ||
		!got.ObservedAt.Before(got.ExpiresAt) {
		return deny()
	}
	got.Fence = pd.InventoryRevisionFence{Scope: binding.Scope, ProviderID: binding.ProviderID, ClusterUID: binding.ClusterUID,
		PoolRevision: uint64(poolRevision), TopologyRevision: uint64(topologyRevision)}
	got.ObservedAt, got.ExpiresAt = got.ObservedAt.UTC(), got.ExpiresAt.UTC()
	return got, nil
}

func (r *PoolGrantReader) AuthorizeComputePoolRead(ctx context.Context, principal identity.WorkloadPrincipal, binding pd.InventoryPoolBinding) error {
	_, err := r.Read(ctx, principal, binding)
	return err
}

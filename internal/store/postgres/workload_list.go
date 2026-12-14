package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// WorkloadListParams must come from a freshly authenticated, independently
// authorized caller. A cursor never grants access. ProjectIDs is an explicit
// allowlist, not a wildcard. Each page reads the current database snapshot.
type WorkloadListParams struct {
	TenantID   string
	ProjectIDs []string
	Limit      int
	After      *WorkloadListPosition
}

type WorkloadListPosition struct {
	CreatedAt  time.Time
	WorkloadID string
}

// WorkloadListItem intentionally excludes request digests, idempotency keys,
// provider-native identities, and raw request bodies.
type WorkloadListItem struct {
	WorkloadID         string
	TenantID           string
	ProjectID          string
	DesiredGeneration  int64
	Version            int64
	DesiredState       string
	ObservedPhase      string
	LatestAllocationID sql.NullString
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

type WorkloadListPage struct {
	Items []WorkloadListItem
	Next  *WorkloadListPosition
}

func validWorkloadListScopeID(value string) bool {
	return value != "" && len(value) <= 2048 && utf8.ValidString(value) && strings.TrimSpace(value) == value && strings.IndexFunc(value, unicode.IsControl) < 0
}

func buildWorkloadListQuery(p WorkloadListParams) (string, []any, error) {
	if !validWorkloadListScopeID(p.TenantID) || len(p.ProjectIDs) == 0 || len(p.ProjectIDs) > 256 || p.Limit < 1 || p.Limit > 100 {
		return "", nil, ErrInvalidRequest
	}
	projects := append([]string(nil), p.ProjectIDs...)
	sort.Strings(projects)
	args := []any{p.TenantID}
	placeholders := make([]string, 0, len(projects))
	for i, project := range projects {
		if !validWorkloadListScopeID(project) {
			return "", nil, ErrInvalidRequest
		}
		if i > 0 && project == projects[i-1] {
			continue
		}
		args = append(args, project)
		placeholders = append(placeholders, fmt.Sprintf("$%d", len(args)))
	}
	query := `SELECT workload_id, tenant_id, project_id, desired_generation, version, desired_state, observed_phase, latest_allocation_id, created_at, updated_at
 FROM public.compute_workloads WHERE tenant_id=$1 AND project_id IN (` + strings.Join(placeholders, ",") + ")"
	if p.After != nil {
		if p.After.CreatedAt.IsZero() || !validWorkloadListScopeID(p.After.WorkloadID) || len(p.After.WorkloadID) > 256 {
			return "", nil, ErrInvalidRequest
		}
		args = append(args, p.After.CreatedAt.UTC(), p.After.WorkloadID)
		query += fmt.Sprintf(` AND (created_at < $%d OR (created_at = $%d AND workload_id COLLATE "C" > $%d))`, len(args)-1, len(args)-1, len(args))
	}
	args = append(args, p.Limit+1)
	query += fmt.Sprintf(` ORDER BY created_at DESC, workload_id COLLATE "C" ASC LIMIT $%d`, len(args))
	return query, args, nil
}

func workloadListFollows(prev, next WorkloadListPosition) bool {
	return next.CreatedAt.Before(prev.CreatedAt) || (next.CreatedAt.Equal(prev.CreatedAt) && next.WorkloadID > prev.WorkloadID)
}

// ListWorkloads is a read-only keyset page. It does not promise a fixed
// snapshot across requests: inserts/updates/deletes may change later pages.
// The service must independently authorize every page before projecting it.
func (r *Repository) ListWorkloads(ctx context.Context, p WorkloadListParams) (WorkloadListPage, error) {
	query, args, err := buildWorkloadListQuery(p)
	if err != nil {
		return WorkloadListPage{}, err
	}
	if r == nil || r.db == nil || ctx == nil {
		return WorkloadListPage{}, ErrInvalidRequest
	}
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return WorkloadListPage{}, fmt.Errorf("query Workload list: %w", err)
	}
	defer rows.Close()
	allowed := make(map[string]bool, len(p.ProjectIDs))
	for _, project := range p.ProjectIDs {
		allowed[project] = true
	}
	seen := make(map[string]bool, p.Limit+1)
	items := make([]WorkloadListItem, 0, p.Limit+1)
	previous := p.After
	for rows.Next() {
		var item WorkloadListItem
		if err := rows.Scan(&item.WorkloadID, &item.TenantID, &item.ProjectID, &item.DesiredGeneration, &item.Version, &item.DesiredState, &item.ObservedPhase, &item.LatestAllocationID, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return WorkloadListPage{}, fmt.Errorf("scan Workload list: %w", err)
		}
		position := WorkloadListPosition{CreatedAt: item.CreatedAt, WorkloadID: item.WorkloadID}
		if len(items) >= p.Limit+1 || item.TenantID != p.TenantID || !allowed[item.ProjectID] || seen[item.WorkloadID] || !validWorkloadListScopeID(item.WorkloadID) || len(item.WorkloadID) > 256 || item.CreatedAt.IsZero() || item.UpdatedAt.IsZero() || item.DesiredGeneration < 1 || item.Version < 1 || (previous != nil && !workloadListFollows(*previous, position)) {
			return WorkloadListPage{}, fmt.Errorf("invalid persisted Workload list row")
		}
		seen[item.WorkloadID] = true
		items = append(items, item)
		previous = &position
	}
	if err := rows.Err(); err != nil {
		return WorkloadListPage{}, fmt.Errorf("iterate Workload list: %w", err)
	}
	if err := rows.Close(); err != nil {
		return WorkloadListPage{}, fmt.Errorf("close Workload list: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return WorkloadListPage{}, err
	}
	page := WorkloadListPage{Items: items}
	if len(items) > p.Limit {
		last := items[p.Limit-1]
		page.Items = items[:p.Limit:p.Limit]
		page.Next = &WorkloadListPosition{CreatedAt: last.CreatedAt, WorkloadID: last.WorkloadID}
	}
	return page, nil
}

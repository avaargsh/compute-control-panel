package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestWorkloadListQueryPlan(t *testing.T) {
	now := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	p := WorkloadListParams{TenantID: "tenant", ProjectIDs: []string{"p2", "p1", "p2"}, Limit: 2, After: &WorkloadListPosition{CreatedAt: now, WorkloadID: "w1"}}
	query, args, err := buildWorkloadListQuery(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"tenant_id=$1", "project_id IN ($2,$3)", `created_at < $4 OR (created_at = $4 AND workload_id COLLATE "C" > $5)`, `ORDER BY created_at DESC, workload_id COLLATE "C" ASC LIMIT $6`} {
		if !strings.Contains(query, part) {
			t.Fatalf("missing %q in %s", part, query)
		}
	}
	if !reflect.DeepEqual(args, []any{"tenant", "p1", "p2", now, "w1", 3}) {
		t.Fatalf("args: %#v", args)
	}
	if p.ProjectIDs[0] != "p2" {
		t.Fatal("mutated grants")
	}
	p.After = nil
	p.ProjectIDs = []string{"x' OR 1=1 --"}
	query, args, err = buildWorkloadListQuery(p)
	if err != nil || strings.Contains(query, p.ProjectIDs[0]) || !reflect.DeepEqual(args, []any{"tenant", p.ProjectIDs[0], 3}) {
		t.Fatalf("parameter binding: %q %#v %v", query, args, err)
	}
}

func TestWorkloadListRejectsInvalidScope(t *testing.T) {
	for _, p := range []WorkloadListParams{
		{}, {TenantID: "t", Limit: 20}, {TenantID: "t", ProjectIDs: []string{"p"}, Limit: 0}, {TenantID: "t", ProjectIDs: []string{"p"}, Limit: 101}, {TenantID: "t", ProjectIDs: []string{""}, Limit: 20}, {TenantID: "t\x00", ProjectIDs: []string{"p"}, Limit: 20}, {TenantID: "t", ProjectIDs: []string{"p"}, Limit: 20, After: &WorkloadListPosition{WorkloadID: "w"}}, {TenantID: "t", ProjectIDs: make([]string, 257), Limit: 20},
	} {
		if _, _, err := buildWorkloadListQuery(p); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("invalid params accepted: %+v", p)
		}
	}
}

type workloadListTestConnector struct {
	values [][]driver.Value
	endErr error
}

func (c workloadListTestConnector) Connect(context.Context) (driver.Conn, error) {
	return &workloadListTestConn{c}, nil
}
func (c workloadListTestConnector) Driver() driver.Driver { return workloadListTestDriver{} }

type workloadListTestDriver struct{}

func (workloadListTestDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("unexpected Open")
}

type workloadListTestConn struct{ workloadListTestConnector }

func (*workloadListTestConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected Prepare")
}
func (*workloadListTestConn) Close() error              { return nil }
func (*workloadListTestConn) Begin() (driver.Tx, error) { return nil, errors.New("unexpected Begin") }
func (c *workloadListTestConn) QueryContext(_ context.Context, q string, a []driver.NamedValue) (driver.Rows, error) {
	if !strings.Contains(q, "tenant_id=$1") || len(a) < 3 || a[0].Value != "t" || a[1].Value != "p" {
		return nil, fmt.Errorf("unexpected query scope")
	}
	return &workloadListTestRows{values: c.values, endErr: c.endErr}, nil
}

type workloadListTestRows struct {
	values [][]driver.Value
	endErr error
	i      int
}

func (*workloadListTestRows) Columns() []string {
	return []string{"workload_id", "tenant_id", "project_id", "desired_generation", "version", "desired_state", "observed_phase", "latest_allocation_id", "created_at", "updated_at"}
}
func (*workloadListTestRows) Close() error { return nil }
func (r *workloadListTestRows) Next(dst []driver.Value) error {
	if r.i >= len(r.values) {
		if r.endErr != nil {
			return r.endErr
		}
		return io.EOF
	}
	copy(dst, r.values[r.i])
	r.i++
	return nil
}

func TestWorkloadListPageProjection(t *testing.T) {
	now := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	row := func(id, tenant, project string, created time.Time) []driver.Value {
		return []driver.Value{id, tenant, project, int64(1), int64(1), "ACTIVE", "ACCEPTED", nil, created, now}
	}
	p := WorkloadListParams{TenantID: "t", ProjectIDs: []string{"p"}, Limit: 2}
	for _, tc := range []struct {
		name   string
		rows   [][]driver.Value
		endErr error
		after  *WorkloadListPosition
		count  int
		next   string
		fail   bool
	}{
		{name: "lookahead", rows: [][]driver.Value{row("a", "t", "p", now), row("b", "t", "p", now), row("c", "t", "p", now.Add(-time.Second))}, count: 2, next: "b"},
		{name: "exact page", rows: [][]driver.Value{row("a", "t", "p", now), row("b", "t", "p", now)}, count: 2},
		{name: "empty", count: 0},
		{name: "foreign tenant lookahead", rows: [][]driver.Value{row("a", "t", "p", now), row("b", "t", "p", now), row("c", "foreign", "p", now)}, fail: true},
		{name: "foreign project", rows: [][]driver.Value{row("a", "t", "other", now)}, fail: true},
		{name: "duplicate", rows: [][]driver.Value{row("a", "t", "p", now), row("a", "t", "p", now)}, fail: true},
		{name: "out of order", rows: [][]driver.Value{row("b", "t", "p", now), row("a", "t", "p", now)}, fail: true},
		{name: "outside cursor", rows: [][]driver.Value{row("a", "t", "p", now)}, after: &WorkloadListPosition{CreatedAt: now, WorkloadID: "a"}, fail: true},
		{name: "iteration error", rows: [][]driver.Value{row("a", "t", "p", now)}, endErr: errors.New("broken stream"), fail: true},
		{name: "excess rows", rows: [][]driver.Value{row("a", "t", "p", now), row("b", "t", "p", now), row("c", "t", "p", now), row("d", "t", "p", now)}, fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := sql.OpenDB(workloadListTestConnector{values: tc.rows, endErr: tc.endErr})
			defer db.Close()
			q := p
			q.After = tc.after
			page, err := (&Repository{db: db}).ListWorkloads(context.Background(), q)
			if tc.fail {
				if err == nil || page.Items != nil || page.Next != nil {
					t.Fatalf("partial or invalid page: %+v %v", page, err)
				}
				return
			}
			if err != nil || page.Items == nil || len(page.Items) != tc.count {
				t.Fatalf("page: %+v %v", page, err)
			}
			if tc.next == "" {
				if page.Next != nil {
					t.Fatal("unexpected next")
				}
			} else if page.Next == nil || page.Next.WorkloadID != tc.next || !page.Next.CreatedAt.Equal(now) {
				t.Fatalf("next: %+v", page.Next)
			}
		})
	}
}

package postgres

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func TestWorkloadListPostgresKeyset(t *testing.T) {
	db := openIntegrationDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	prefix := "workload-list-" + randomSuffix(t)
	tenant, foreign := prefix+"-tenant", prefix+"-foreign"
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := db.ExecContext(cleanup, "DELETE FROM public.compute_workloads WHERE tenant_id IN ($1,$2)", tenant, foreign); err != nil {
			t.Errorf("cleanup Workload list fixtures: %v", err)
		}
	})
	now := time.Date(2026, 12, 14, 8, 0, 0, 123456000, time.UTC)
	insert := func(id, owner, project string, created time.Time) {
		t.Helper()
		_, err := db.ExecContext(ctx, `INSERT INTO public.compute_workloads
 (workload_id,tenant_id,project_id,owner_service,owner_resource_type,owner_resource_id,normalized_request,request_digest,idempotency_key,desired_state,observed_phase,created_at,updated_at)
 VALUES ($1,$2,$3,'agent-runtime','run','fixture','{}'::jsonb,$4,$1,'ACTIVE','ACCEPTED',$5,$5)`, prefix+id, owner, project, testDigest([]byte("{}")), created)
		if err != nil {
			t.Fatal(err)
		}
	}
	insert("-a", tenant, "p1", now)
	insert("-b", tenant, "p2", now)
	insert("-c", tenant, "p1", now.Add(-time.Second))
	insert("-foreign", foreign, "p1", now.Add(time.Second))
	insert("-hidden", tenant, "hidden", now.Add(time.Second))
	repo := &Repository{db: db}
	p := WorkloadListParams{TenantID: tenant, ProjectIDs: []string{"p2", "p1"}, Limit: 2}
	expect := func(page WorkloadListPage, err error, ids ...string) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		got := make([]string, 0, len(page.Items))
		want := make([]string, 0, len(ids))
		for _, id := range ids {
			want = append(want, prefix+id)
		}
		for _, item := range page.Items {
			got = append(got, item.WorkloadID)
			if item.TenantID != tenant || item.LatestAllocationID.Valid {
				t.Fatalf("unexpected fixture projection: %+v", item)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("page IDs = %v; want %v", got, want)
		}
	}
	first, err := repo.ListWorkloads(ctx, p)
	expect(first, err, "-a", "-b")
	if first.Next == nil || first.Next.WorkloadID != prefix+"-b" || !first.Next.CreatedAt.Equal(now) {
		t.Fatalf("first cursor: %+v", first.Next)
	}
	// Writes committed between requests must not move the page boundary when
	// ordering keys stay fixed. Newer inserts are visible after a fresh scan.
	insert("-new", tenant, "p1", now.Add(time.Minute))
	insert("-older", tenant, "p2", now.Add(-2*time.Second))
	if _, err := db.ExecContext(ctx, "UPDATE public.compute_workloads SET version=9007199254740993, updated_at=$1 WHERE workload_id=$2", now.Add(time.Minute), prefix+"-c"); err != nil {
		t.Fatal(err)
	}
	p.After = first.Next
	second, err := repo.ListWorkloads(ctx, p)
	expect(second, err, "-c", "-older")
	if second.Next != nil || second.Items[0].Version != 9007199254740993 {
		t.Fatalf("final page: %+v", second)
	}
	p.After = nil
	p.Limit = 100
	p.ProjectIDs = []string{"p1"}
	fresh, err := repo.ListWorkloads(ctx, p)
	expect(fresh, err, "-new", "-a", "-c")
	p.ProjectIDs = []string{"not-granted-fixture"}
	empty, err := repo.ListWorkloads(ctx, p)
	expect(empty, err)
	if empty.Items == nil || empty.Next != nil {
		t.Fatalf("invalid empty page: %+v", empty)
	}
	t.Log("workload_list_pg=PASS tenant_scope=verified project_scope=verified keyset_ties=verified between_page_writes=observed int64=lossless")
}

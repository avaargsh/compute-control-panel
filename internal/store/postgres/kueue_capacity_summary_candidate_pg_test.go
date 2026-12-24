package postgres

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/pgtest"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// Rollback-only fixture: no installed schema or production reader grant.
func TestKueueCapacitySummaryCandidatePostgres(t *testing.T) {
	db := openIntegrationDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	type fixture struct {
		req            provider.Request
		ns, allocation string
		source         provider.KueueV1Beta2QueueBindingCandidate
		mapping        provider.KueueCapacityByteMapping
	}
	makeFixture := func(tenant, providerID, quantity string) fixture {
		req, ns, name, uid, allocation := kueueCapacityCreateFixtureForScope(t, ctx, db, tenant, providerID)
		source, mapping := capacitySummarySource(req, ns, name, uid, quantity)
		return fixture{req, ns, allocation, source, mapping}
	}
	tenant := "tenant-summary-" + randomSuffix(t)
	first := makeFixture(tenant, "", "24Gi")
	providerID := first.req.ProviderID
	second := makeFixture(tenant, providerID, "16Gi")
	otherCluster := makeFixture(tenant, providerID, "8Gi")
	otherCluster.mapping.ClusterID = "cluster-b"
	otherRevision := makeFixture(tenant, providerID, "8Gi")
	otherRevision.mapping.Revision = "mapping-r2"
	otherQueue := makeFixture(tenant, providerID, "8Gi")
	otherQueue.source.Binding.ClusterQueue.UID = "cluster-queue-recreated"
	otherTenant := makeFixture("tenant-other-"+randomSuffix(t), providerID, "8Gi")
	otherProvider := makeFixture(tenant, "", "8Gi")
	conn, release, err := pgtest.LockCatalogConn(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	body, err := os.ReadFile("../../../migrations/candidates/kueue_capacity_evidence.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(string(body))
	read := func(tenant, providerID string) []KueueCapacityEvidenceSubtotal {
		t.Helper()
		got, err := ReadKueueCapacityEvidenceSummaryCandidate(ctx, tx, tenant, providerID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := read(tenant, providerID); len(got) != 0 {
		t.Fatalf("empty evidence: %+v", got)
	}
	record := func(f fixture, seq uint64, wantChanged bool) {
		t.Helper()
		if _, changed, err := RecordKueueCapacityEvidenceCandidate(ctx, tx, f.ns, f.allocation, f.req, f.source, f.mapping, seq); err != nil || changed != wantChanged {
			t.Fatalf("record: changed=%t want=%t err=%v", changed, wantChanged, err)
		}
	}
	for _, f := range []fixture{first, second, otherCluster, otherRevision, otherQueue, otherTenant, otherProvider} {
		record(f, 1, true)
	}
	record(second, 1, false)
	second.source.Binding.Job.KueueWorkload.ResourceVersion = "newer"
	record(second, 2, true)
	check := func(wantUnconfirmed int64) {
		t.Helper()
		groups := read(tenant, providerID)
		if len(groups) != 4 {
			t.Fatalf("group count: %+v", groups)
		}
		var found bool
		for _, g := range groups {
			if g.Mapping == first.mapping && g.ClusterQueueUID == first.source.Binding.ClusterQueue.UID {
				found = true
				wantRows := 0
				if wantUnconfirmed != 0 {
					wantRows = 1
				}
				if g.RetainedEvidenceBytes != 40<<30 || g.EvidenceRows != 2 || g.UnconfirmedLineageBytes != wantUnconfirmed || g.UnconfirmedLineageRows != wantRows {
					t.Fatalf("main subtotal: %+v", g)
				}
			} else if g.RetainedEvidenceBytes != 8<<30 || g.EvidenceRows != 1 || g.UnconfirmedLineageRows != 0 {
				t.Fatalf("mixed mapping or queue incarnation: %+v", g)
			}
		}
		if !found {
			t.Fatal("missing primary subtotal")
		}
	}
	check(0)
	for _, f := range []fixture{otherTenant, otherProvider} {
		groups := read(f.req.TenantID, f.req.ProviderID)
		if len(groups) != 1 || groups[0].RetainedEvidenceBytes != 8<<30 {
			t.Fatalf("scope leaked: %+v", groups)
		}
	}
	exec(`UPDATE public.compute_workloads SET desired_generation=desired_generation+1,
		desired_state='DELETE_REQUESTED',observed_phase='RELEASING',version=version+1
		WHERE tenant_id=$1 AND workload_id=$2`, first.req.TenantID, first.req.WorkloadID)
	check(24 << 30)
	// A corrupt digest must reject the complete result, never return the
	// unaffected groups alone. The owner-only raw mutation is rolled back.
	exec("SAVEPOINT corrupt")
	exec(`UPDATE public.kueue_capacity_reservation_evidence
		SET read_sequence=read_sequence+1,
		    evidence=jsonb_set(evidence,'{Reservation,ReadSequence}',to_jsonb(read_sequence+1)),
		    evidence_digest=$3 WHERE tenant_id=$1 AND allocation_id=$2`, second.req.TenantID, second.allocation, "sha256:"+strings.Repeat("0", 64))
	if got, err := ReadKueueCapacityEvidenceSummaryCandidate(ctx, tx, tenant, providerID); err == nil || got != nil {
		t.Fatalf("partial corrupt summary: %+v %v", got, err)
	}
	exec("ROLLBACK TO SAVEPOINT corrupt")
	check(24 << 30)
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var absent bool
	if err := db.QueryRowContext(ctx, `SELECT pg_catalog.to_regclass('public.kueue_capacity_reservation_evidence') IS NULL`).Scan(&absent); err != nil || !absent {
		t.Fatalf("candidate schema escaped rollback: %t %v", absent, err)
	}
	t.Log("kueue_capacity_summary=PASS postgres=real tenant_provider=isolated mapping_queue=isolated replay=noop unconfirmed=retained corrupt=denied schema=rolled_back budget_authority=false")
}

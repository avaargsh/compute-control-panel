package provider

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The receipt lookup must retain duplicate detection (LIMIT 2); a unique
// index would change the snapshot write contract instead of optimizing reads.
func TestPostgresDRAReceiptLookupIndex(t *testing.T) {
	db := openProviderPostgresDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Make catalog deparsing independent of the caller's search_path.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path = pg_catalog"); err != nil {
		t.Fatal(err)
	}

	const query = `SELECT pg_catalog.pg_get_indexdef(i.indexrelid), i.indisunique, i.indisvalid, i.indisready
FROM pg_catalog.pg_index AS i
JOIN pg_catalog.pg_class AS c ON c.oid = i.indexrelid
JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relname = 'kueue_predelete_dra_receipt_lookup_idx'
AND i.indrelid = 'public.kueue_job_pre_delete_dra_snapshots'::regclass`
	var definition string
	var unique, valid, ready bool
	if err := tx.QueryRowContext(ctx, query).Scan(&definition, &unique, &valid, &ready); err != nil {
		t.Fatalf("receipt lookup index missing or unreadable: %v", err)
	}
	const want = "CREATE INDEX kueue_predelete_dra_receipt_lookup_idx ON public.kueue_job_pre_delete_dra_snapshots USING btree (namespace, tenant_id, provider_id, claim_name, claim_uid, pod_uid, delete_operation_id)"
	if definition != want || unique || !valid || !ready {
		t.Fatalf("unexpected lookup index: %s unique=%t valid=%t ready=%t", definition, unique, valid, ready)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Exercise the same projection, equality predicates, ordering and limit
	// as #226 against a real committed fixture in the disposable database.
	// The optimizer is not forced: tiny CI tables may prefer a sequential
	// scan. This is diagnostic evidence, not a latency or index-use guarantee.
	store, err := NewPostgresKueueJobBindingStore(db)
	if err != nil {
		t.Fatal(err)
	}
	create := uniqueKueueRequest(t)
	const namespace = "tenant-a"
	suffix := strings.TrimPrefix(create.OperationID, "op-")
	jobName, jobUID := "job-"+suffix, "job-uid-"+suffix
	remove := preDeleteDeleteRequest(create, namespace, jobName, jobUID)
	if err := store.PutCreatePin(namespace, create, jobName, jobUID); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.PutPreDeleteDRASnapshot(namespace, remove,
		preDeleteSnapshotFixture(create, remove, namespace, jobName, jobUID))
	if err != nil {
		t.Fatal(err)
	}

	planCtx, cancelPlan := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelPlan()
	const explain = "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) SELECT " + kueuePreDeleteSnapshotColumns +
		" FROM public.kueue_job_pre_delete_dra_snapshots" +
		" WHERE namespace=$1 AND tenant_id=$2 AND provider_id=$3 AND claim_name=$4 AND claim_uid=$5 AND pod_uid=$6" +
		" ORDER BY delete_operation_id LIMIT 2"
	var raw []byte
	if err := db.QueryRowContext(planCtx, explain, namespace, create.TenantID, create.ProviderID,
		snapshot.Claim.Name, snapshot.Claim.UID, snapshot.Pod.UID).Scan(&raw); err != nil {
		t.Fatalf("explain exact receipt lookup: %v", err)
	}
	var plans []struct {
		Plan struct {
			ActualRows float64 `json:"Actual Rows"`
		} `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 || plans[0].Plan.ActualRows != 1 {
		t.Fatalf("expected one matching fixture in analyzed plan: %s err=%v", raw, err)
	}
	t.Logf("receipt lookup natural PostgreSQL plan: %s", raw)
}

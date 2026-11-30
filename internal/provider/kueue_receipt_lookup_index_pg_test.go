package provider

import (
	"context"
	"testing"
	"time"
)

// The receipt lookup must retain duplicate detection (LIMIT 2); a unique
// index would change the snapshot write contract instead of optimizing reads.
func TestPostgresDRAReceiptLookupIndex(t *testing.T) {
	db := openProviderPostgresDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const query = `SELECT pg_catalog.pg_get_indexdef(i.indexrelid), i.indisunique, i.indisvalid, i.indisready
FROM pg_catalog.pg_index AS i
JOIN pg_catalog.pg_class AS c ON c.oid = i.indexrelid
JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relname = 'kueue_predelete_dra_receipt_lookup_idx'
AND i.indrelid = 'public.kueue_job_pre_delete_dra_snapshots'::regclass`
	var definition string
	var unique, valid, ready bool
	if err := db.QueryRowContext(ctx, query).Scan(&definition, &unique, &valid, &ready); err != nil {
		t.Fatalf("receipt lookup index missing or unreadable: %v", err)
	}
	const want = "CREATE INDEX kueue_predelete_dra_receipt_lookup_idx ON public.kueue_job_pre_delete_dra_snapshots USING btree (namespace, tenant_id, provider_id, claim_name, claim_uid, pod_uid, delete_operation_id)"
	if definition != want || unique || !valid || !ready {
		t.Fatalf("unexpected lookup index: %s unique=%t valid=%t ready=%t", definition, unique, valid, ready)
	}
}

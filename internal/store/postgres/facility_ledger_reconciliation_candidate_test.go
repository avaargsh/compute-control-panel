package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

func checkFacilityLedgerReconciliationInventoryCandidate(t *testing.T, ctx context.Context, db *sql.DB, facilityID, globalID, shadowID string) {
	t.Helper()
	type inventory struct {
		Disposition                                   string
		GlobalRows, Held, Unknown, Released, Unsigned int
		ShadowHold                                    bool
		PowerRows, CoolingRows, Preflights            int
		GlobalDomains, ShadowScopes                   []byte
	}
	type rowQuery interface {
		QueryRowContext(context.Context, string, ...any) *sql.Row
	}
	read := func(q rowQuery, allocationID string) inventory {
		t.Helper()
		var got inventory
		if err := q.QueryRowContext(ctx, `SELECT disposition,global_rows,global_held_rows,global_unknown_rows,
			global_released_rows,global_unsigned_rows,shadow_hold_present,shadow_power_rows,shadow_cooling_rows,
			shadow_preflight_rows,global_domains,shadow_scopes
			FROM public.compute_facility_ledger_reconciliation_candidate WHERE allocation_id=$1`, allocationID).
			Scan(&got.Disposition, &got.GlobalRows, &got.Held, &got.Unknown, &got.Released, &got.Unsigned,
				&got.ShadowHold, &got.PowerRows, &got.CoolingRows, &got.Preflights, &got.GlobalDomains, &got.ShadowScopes); err != nil {
			t.Fatal(err)
		}
		return got
	}
	// One MVCC snapshot of both ledgers, without acquiring writer locks.
	ro, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Rollback()
	var readOnly bool
	if err := ro.QueryRowContext(ctx, "SELECT current_setting('transaction_read_only')='on'").Scan(&readOnly); err != nil || !readOnly {
		t.Fatalf("reconciliation snapshot read only=%t err=%v", readOnly, err)
	}
	initialGlobal, initialShadow := read(ro, globalID), read(ro, shadowID)
	if initialGlobal.Disposition != "GLOBAL_ONLY_REVIEW" || initialGlobal.GlobalRows != 2 ||
		initialGlobal.Held != 2 || initialGlobal.Unsigned != 2 || initialGlobal.Unknown != 0 || initialGlobal.Released != 0 || initialGlobal.ShadowHold {
		t.Fatalf("global-only inventory: %+v", initialGlobal)
	}
	if initialShadow.Disposition != "SHADOW_ONLY_REVIEW" || initialShadow.GlobalRows != 0 || !initialShadow.ShadowHold ||
		initialShadow.PowerRows != 3 || initialShadow.CoolingRows != 3 || initialShadow.Preflights != 0 {
		t.Fatalf("shadow-only inventory: %+v", initialShadow)
	}
	type domain struct {
		DomainID        string `json:"domain_id"`
		Kind            string `json:"kind"`
		Watts           int64  `json:"watts"`
		AccountingState string `json:"accounting_state"`
	}
	var domains []domain
	if err := json.Unmarshal(initialGlobal.GlobalDomains, &domains); err != nil || len(domains) != 2 {
		t.Fatalf("global domain inventory: %s %v", initialGlobal.GlobalDomains, err)
	}
	wantDomains := []domain{
		{DomainID: facilityID + "-shared-cdu", Kind: "COOLING", Watts: 8000, AccountingState: "RESERVED"},
		{DomainID: facilityID + "-shared-feed", Kind: "POWER", Watts: 8000, AccountingState: "RESERVED"},
	}
	if !slices.Equal(domains, wantDomains) {
		t.Fatalf("global physical domain identities changed: %+v", domains)
	}
	type scope struct {
		Kind      string `json:"kind"`
		ScopeKind string `json:"scope_kind"`
		ScopeID   string `json:"scope_id"`
		SourceID  string `json:"source_id"`
		Watts     int64  `json:"watts"`
	}
	var scopes []scope
	if err := json.Unmarshal(initialShadow.ShadowScopes, &scopes); err != nil || len(scopes) != 6 {
		t.Fatalf("shadow scope inventory: %s %v", initialShadow.ShadowScopes, err)
	}
	want := []scope{
		{Kind: "POWER", ScopeKind: "facility", Watts: 8000},
		{Kind: "POWER", ScopeKind: "rack", ScopeID: "rack-1", Watts: 8000},
		{Kind: "POWER", ScopeKind: "power-domain", ScopeID: "shared-feed", Watts: 8000},
		{Kind: "COOLING", ScopeKind: "facility", Watts: 8000},
		{Kind: "COOLING", ScopeKind: "cooling-domain", ScopeID: "domain-1", Watts: 8000},
		{Kind: "COOLING", ScopeKind: "cdu", ScopeID: "shared", SourceID: "shared-source", Watts: 8000},
	}
	for _, s := range scopes {
		i := slices.Index(want, s)
		if i < 0 {
			t.Fatalf("unexpected or duplicate legacy scope: %+v", s)
		}
		want = slices.Delete(want, i, i+1)
	}
	if len(want) != 0 {
		t.Fatalf("missing legacy scopes: %+v", want)
	}
	if err := ro.Commit(); err != nil {
		t.Fatal(err)
	}

	// Deliberately invalid administrative fixtures are rollback-only. The
	// report must not infer a release from uncertainty or a duplicate from
	// equal allocation IDs, and it must preserve released receipt history.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE public.compute_operations SET fence_token=2 WHERE compute_operation_id IN
		(SELECT create_operation_id FROM public.compute_facility_capacity_reservations WHERE allocation_id=$1)`, globalID)
	if got := read(tx, globalID); got.Disposition != "GLOBAL_ONLY_REVIEW" || got.Unknown != 2 || got.Held != 2 {
		t.Fatalf("unknown capacity not conservatively held: %+v", got)
	}
	exec(`UPDATE public.compute_facility_capacity_reservations SET state='RELEASED',released_at=clock_timestamp(),
		release_event_id='sha256:' || repeat('a',64),release_evidence_digest='sha256:' || repeat('b',64) WHERE allocation_id=$1`, globalID)
	if got := read(tx, globalID); got.Disposition != "GLOBAL_RELEASED_HISTORY" || got.GlobalRows != 2 || got.Released != 2 || got.Held != 0 {
		t.Fatalf("released history not retained: %+v", got)
	}
	// Copy receipt shape against the other fixture's exact accepted
	// identity. Equal-looking watts and allocation do not prove overlap
	// equivalence without a historical approved physical mapping.
	exec(`INSERT INTO public.compute_facility_capacity_reservations
		(allocation_id,workload_id,tenant_id,provider_id,desired_generation,create_operation_id,
		 domain_id,kind,domain_revision,watts,evidence_digest,evidence_valid_until,
		 telemetry_mode,telemetry_source_id,telemetry_key_digest,
		 qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until,qualification_watts,
		 topology_revision,topology_evidence_digest,topology_valid_until,topology_manifest_digest,reserved_at)
		SELECT s.allocation_id,s.workload_id,s.tenant_id,s.provider_id,s.generation,s.create_operation_id,
		 r.domain_id,r.kind,r.domain_revision,r.watts,r.evidence_digest,r.evidence_valid_until,
		 r.telemetry_mode,r.telemetry_source_id,r.telemetry_key_digest,
		 r.qualification_evidence_type,r.qualification_revision,r.qualification_evidence_digest,r.qualification_valid_until,r.qualification_watts,
		 r.topology_revision,r.topology_evidence_digest,r.topology_valid_until,r.topology_manifest_digest,r.reserved_at
		FROM public.compute_facility_capacity_reservations r CROSS JOIN ccp_thermal_shadow_candidate.reservations s
		WHERE r.allocation_id=$1 AND s.allocation_id=$2`, globalID, shadowID)
	if got := read(tx, shadowID); got.Disposition != "OVERLAP_REVIEW" || got.GlobalRows != 2 || got.Held != 2 ||
		!got.ShadowHold || got.PowerRows != 3 || got.CoolingRows != 3 || !reflect.DeepEqual(got.ShadowScopes, initialShadow.ShadowScopes) {
		t.Fatalf("overlap silently deduplicated or rewritten: %+v", got)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(read(db, globalID), initialGlobal) || !reflect.DeepEqual(read(db, shadowID), initialShadow) {
		t.Fatal("reconciliation fixture changed persisted accounting")
	}
	t.Log("facility_ledger_reconciliation_inventory=PASS postgres=real global_only=1 shadow_only=1 overlap=review unknown=held release_history=retained scope_identity=exact readonly=true rollback=verified migration=false production=false")
}

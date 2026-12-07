package postgres

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/observation"
)

func checkFacilityMappedReconciliationCandidate(t *testing.T, ctx context.Context, db *sql.DB, facilityID string, shadow observation.VerifiedFacilityAssessment) {
	t.Helper()
	pin := facility.MappingPin{FacilityID: facilityID, TopologyRevision: "topology-1", TopologyDigest: shadow.Digests().TopologySHA256}
	entries := []facility.MappingEntry{
		{Scope: facility.ConstraintScope{Kind: facility.Power, Scope: facility.ScopeFacility}, Domain: facility.Domain{Kind: facility.Power, ID: facilityID + "-site-power"}},
		{Scope: facility.ConstraintScope{Kind: facility.Power, Scope: facility.ScopeRack, ID: "rack-1"}, Domain: facility.Domain{Kind: facility.Power, ID: facilityID + "-rack-1"}},
		{Scope: facility.ConstraintScope{Kind: facility.Power, Scope: facility.ScopePowerDomain, ID: "shared-feed"}, Domain: facility.Domain{Kind: facility.Power, ID: facilityID + "-shared-feed"}},
		{Scope: facility.ConstraintScope{Kind: facility.Cooling, Scope: facility.ScopeFacility}, Domain: facility.Domain{Kind: facility.Cooling, ID: facilityID + "-site-cooling"}},
		{Scope: facility.ConstraintScope{Kind: facility.Cooling, Scope: facility.ScopeCoolingDomain, ID: "domain-1"}, Domain: facility.Domain{Kind: facility.Cooling, ID: facilityID + "-loop-1"}},
		{Scope: facility.ConstraintScope{Kind: facility.Cooling, Scope: facility.ScopeCDU, ID: "shared", SourceID: "shared-source"}, Domain: facility.Domain{Kind: facility.Cooling, ID: facilityID + "-shared-cdu"}},
	}
	build := func(p facility.MappingPin, rows []facility.MappingEntry) *facility.CanonicalMapping {
		t.Helper()
		m, err := facility.NewCanonicalMapping(p, rows)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := build(pin, entries)
	deny := func(id string, mapping *facility.CanonicalMapping) {
		t.Helper()
		got, err := previewFacilityMappedReconciliationCandidate(ctx, db, id, mapping)
		if !errors.Is(err, errFacilityFence) || !reflect.DeepEqual(got, facilityMappedReconciliationCandidate{}) {
			t.Fatalf("unproven mapping returned report: %+v %v", got, err)
		}
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	deny(facilityID, m)
	exec(`INSERT INTO public.compute_facility_mapping_approvals
		(facility_id,topology_revision,topology_digest,mapping_digest,authority_id,approval_evidence_digest,valid_until)
		VALUES($1,$2,$3,$4,'fixture-reviewer','sha256:' || repeat('b',64),clock_timestamp()+interval '10 minutes')`,
		facilityID, pin.TopologyRevision, pin.TopologyDigest, m.Digest())
	// The original cross-ledger control intentionally creates only the feed
	// and CDU domains. A partial graph must return no report, not a subset.
	deny(facilityID, m)
	for _, entry := range entries {
		if entry.Scope.Scope == facility.ScopePowerDomain || entry.Scope.Scope == facility.ScopeCDU {
			continue
		}
		exec(`INSERT INTO public.compute_facility_capacity_domains
			(domain_id,kind,revision,rated_watts,qualified_watts,operational_watts,safety_margin_watts,
			 unmanaged_watts,actual_managed_watts,evidence_digest,valid_until,telemetry_mode)
			VALUES($1,$2,1,12000,12000,12000,0,0,0,'sha256:' || repeat('a',64),clock_timestamp()+interval '10 minutes','FIXTURE')`,
			entry.Domain.ID, entry.Domain.Kind)
	}
	changed := slices.Clone(entries)
	changed[len(changed)-1].Scope.SourceID = "different-source"
	deny(facilityID, build(pin, changed))
	changed = slices.Clone(entries)
	changed[0].Domain.ID = "different-domain"
	deny(facilityID, build(pin, changed))
	deny(facilityID, build(pin, entries[1:]))
	otherPin := pin
	otherPin.TopologyRevision = "different-topology"
	deny(facilityID, build(otherPin, entries))
	deny("foreign-facility", m)

	got, err := previewFacilityMappedReconciliationCandidate(ctx, db, facilityID, m)
	if err != nil || got.Pin != pin || got.MappingDigest != m.Digest() || got.AsOf.IsZero() ||
		got.ApprovalAuthorityID != "fixture-reviewer" || !validSHA256Digest(got.ApprovalEvidenceDigest) ||
		got.AsOf.Before(got.ApprovedAt) || !got.AsOf.Before(got.ApprovalValidUntil) ||
		got.OtherShadowFacilities != 0 || len(got.Charges) != 6 || len(got.Domains) != 6 {
		t.Fatalf("mapped reconciliation: %+v %v", got, err)
	}
	expected := make(map[facility.Domain]facility.ConstraintScope, len(entries))
	for _, entry := range entries {
		expected[entry.Domain] = entry.Scope
	}
	for _, charge := range got.Charges {
		if scope, ok := expected[charge.Domain]; !ok || scope != charge.Scope ||
			charge.AllocationID != shadow.Allocation().Scope.AllocationID || charge.ShadowWatts != 8000 ||
			charge.GlobalReceiptWatts != 0 || charge.GlobalAccountingState != "" {
			t.Fatalf("legacy exact scope translation: %+v", charge)
		}
		delete(expected, charge.Domain)
	}
	if len(expected) != 0 {
		t.Fatalf("omitted scope translation: %+v", expected)
	}
	shared := 0
	for _, d := range got.Domains {
		if d.OperationalWatts != 12000 || d.ShadowHeldWatts != 8000 || d.GlobalUnknownWatts != 0 {
			t.Fatalf("unexpected domain projection: %+v", d)
		}
		if d.Domain.ID == facilityID+"-shared-feed" || d.Domain.ID == facilityID+"-shared-cdu" {
			if d.GlobalHeldWatts != 8000 || d.KnownCombinedWatts != 16000 || d.ExcessWatts != 4000 {
				t.Fatalf("cross-ledger discrepancy hidden: %+v", d)
			}
			shared++
		} else if d.GlobalHeldWatts != 0 || d.KnownCombinedWatts != 8000 || d.ExcessWatts != 0 {
			t.Fatalf("nested scope double counted: %+v", d)
		}
	}
	if shared != 2 {
		t.Fatalf("shared physical constraints=%d", shared)
	}
	// A report is historical, not approval to write; revocation prevents a
	// fresh mapped report, without changing either ledger.
	exec("UPDATE public.compute_facility_mapping_approvals SET revoked_at=clock_timestamp() WHERE facility_id=$1", facilityID)
	deny(facilityID, m)
	var globalRows, shadowRows int
	if err := db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM public.compute_facility_capacity_reservations WHERE domain_id IN ($1,$2)),
		(SELECT count(*) FROM ccp_thermal_shadow_candidate.reservations WHERE facility_id=$3)`,
		facilityID+"-shared-feed", facilityID+"-shared-cdu", facilityID).Scan(&globalRows, &shadowRows); err != nil || globalRows != 2 || shadowRows != 1 {
		t.Fatalf("mapped preview changed ledger rows: %d/%d %v", globalRows, shadowRows, err)
	}
	t.Log("facility_ledger_mapped_reconciliation=PASS postgres=real mapping=approved historical_manifest=checked scopes=6 shared_domains=2 global_held=8000 shadow_held=8000 known_combined=16000 configured_limit=12000 excess=4000 missing_domain=denied substitution=denied revoked=denied no_ledger_write=true migration=false production=false")
}

package postgres

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
)

// Generate real Ed25519 signatures over synthetic normalized samples.
// This is not a physical meter, Redfish, or CDU acquisition claim.
func prepareFacilitySignedConsumerTelemetryCandidate(t *testing.T, ctx context.Context, admin *sql.DB, repo *Repository, requests []facilityReserveRequest) {
	t.Helper()
	enrolled := make(map[facility.Domain]int64)
	for i := range requests {
		for j := range requests[i].Demands {
			d := &requests[i].Demands[j]
			if revision, ok := enrolled[d.Domain]; ok {
				d.Revision = revision
				continue
			}
			public, private, err := ed25519.GenerateKey(nil)
			if err != nil {
				t.Fatal(err)
			}
			source := "meter-" + d.Domain.ID
			if created, err := repo.registerFacilityTelemetrySourceCandidate(ctx, d.Domain, source, public); !created || err != nil {
				t.Fatalf("register test telemetry source: %t %v", created, err)
			}
			var at time.Time
			if err := admin.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&at); err != nil {
				t.Fatal(err)
			}
			zero := int64(0)
			sample := facility.TelemetrySample{
				SourceID: source, DomainID: d.Domain.ID, Kind: d.Domain.Kind,
				Revision: d.Revision + 1, ObservedAt: at, ValidUntil: at.Add(90 * time.Second),
				Quality: facility.TelemetryGood, OperationalWatts: 12000, UnmanagedWatts: &zero, ActualManagedWatts: &zero,
			}
			payload, err := facility.CanonicalTelemetry(sample)
			if err != nil {
				t.Fatal(err)
			}
			if created, err := repo.applyFacilityTelemetryCandidate(ctx, sample, ed25519.Sign(private, payload)); !created || err != nil {
				t.Fatalf("apply signed synthetic sample: %t %v", created, err)
			}
			enrolled[d.Domain] = sample.Revision
			d.Revision = sample.Revision
		}
	}
}

// Independent administrative writes must wait while the consumer holds
// source and exact sample locks, even after its definer call returns.
func checkFacilityConsumerTelemetryLocksCandidate(t *testing.T, ctx context.Context, admin *sql.DB, demand facilityDemand) {
	t.Helper()
	for _, query := range []string{
		"UPDATE public.compute_facility_telemetry_sources SET state='REVOKED' WHERE domain_id=$1 AND kind=$2",
		"UPDATE public.compute_facility_telemetry_samples SET signature=signature WHERE domain_id=$1 AND kind=$2",
	} {
		func() {
			tx, err := admin.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, "SET LOCAL lock_timeout='100ms'"); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.ExecContext(ctx, query, demand.Domain.ID, demand.Domain.Kind); !facilityCutoverError(err, "55P03", "canceling statement due to lock timeout") {
				t.Fatalf("telemetry lock absent: %s: %v", query, err)
			}
		}()
	}
}

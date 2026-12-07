package postgres

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
)

type facilityTelemetrySource struct {
	mode, id, state string
	key             []byte
	enrolledAt      time.Time
}

// The original source identity and key must not change under a hold.
// Fixture receipts deliberately cannot be upgraded to signed evidence.
type facilityTelemetryPin struct{ mode, id, keyDigest string }

func (s facilityTelemetrySource) pin() facilityTelemetryPin {
	if s.mode == "SIGNED" {
		return facilityTelemetryPin{s.mode, s.id, telemetryDigest(s.key)}
	}
	return facilityTelemetryPin{mode: s.mode}
}

// Called only after current signed evidence has been verified with the domain
// lock held. A newer sample is a decision input, not a rewrite of hold watts.
// Same-revision changes and source substitution remain fenced.
func currentFacilityTelemetry(l facilityLockedDomain, pin facilityTelemetryPin, revision int64, digest string, validUntil time.Time) bool {
	if l.telemetry.pin() != pin || revision <= 0 || l.snapshot.Revision < revision {
		return false
	}
	if l.snapshot.Revision == revision {
		return l.digest == digest && l.validUntil.Equal(validUntil)
	}
	return pin.mode == "SIGNED"
}

func telemetryDigest(payload []byte) string {
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (s facilityTelemetrySource) verifies(sample facility.TelemetrySample, payload, signature []byte) bool {
	return s.mode == "SIGNED" && s.state == "ACTIVE" && s.id == sample.SourceID &&
		!s.enrolledAt.IsZero() && !sample.ObservedAt.Before(s.enrolledAt) &&
		len(s.key) == ed25519.PublicKeySize && ed25519.Verify(ed25519.PublicKey(s.key), payload, signature)
}

func sameWatts(a, b *int64) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

// applyFacilityTelemetryCandidate is an unmounted ingest rehearsal. Source
// enrollment and key trust are administrative inputs; there is no runtime
// source enrollment, mounted adapter or production writer. Lock the global
// domain to serialize samples with reserve, commit, admission and release.
func (r *Repository) applyFacilityTelemetryCandidate(ctx context.Context, s facility.TelemetrySample, signature []byte) (bool, error) {
	payload, err := facility.CanonicalTelemetry(s)
	if err != nil {
		return false, err
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	d := facilityDemand{Domain: facility.Domain{ID: s.DomainID, Kind: s.Kind}}
	l, err := lockFacilityDomain(ctx, tx, d)
	if errors.Is(err, sql.ErrNoRows) {
		return false, errFacilityFence
	}
	if err != nil {
		return false, err
	}
	if err := lockFacilityTelemetrySource(ctx, tx, &l); err != nil {
		return false, err
	}
	if !l.telemetry.verifies(s, payload, signature) || s.OperationalWatts > l.snapshot.QualifiedWatts {
		return false, errFacilityFence
	}
	var previous, previousSignature []byte
	var previousAt time.Time
	err = tx.QueryRowContext(ctx, `SELECT payload,signature,observed_at FROM public.compute_facility_telemetry_samples
		WHERE domain_id=$1 AND kind=$2 AND revision=$3`, s.DomainID, s.Kind, l.snapshot.Revision).Scan(&previous, &previousSignature, &previousAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if s.Revision == l.snapshot.Revision {
		// Only exact verified replay is non-actuating, never a fresh grant.
		if err == nil && bytes.Equal(payload, previous) && bytes.Equal(signature, previousSignature) && l.digest == telemetryDigest(payload) {
			return false, tx.Commit()
		}
		return false, errFacilityFence
	}
	if s.Revision < l.snapshot.Revision || (!previousAt.IsZero() && !s.ObservedAt.After(previousAt)) {
		return false, errFacilityFence
	}
	// The database clock is read after acquiring the domain lock. Waiting
	// for a concurrent reservation must not extend a sample's validity.
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return false, err
	}
	if s.ObservedAt.After(now) || !now.Before(s.ValidUntil) {
		return false, errFacilityFence
	}
	digest := telemetryDigest(payload)
	if _, err := tx.ExecContext(ctx, `INSERT INTO public.compute_facility_telemetry_samples
		(domain_id,kind,revision,source_id,observed_at,valid_until,evidence_digest,payload,signature)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, s.DomainID, s.Kind, s.Revision, s.SourceID, s.ObservedAt, s.ValidUntil, digest, payload, signature); err != nil {
		return false, err
	}
	// Update only operational telemetry, never rated/qualified limits,
	// safety margins, topology or existing accounting rows.
	if _, err := tx.ExecContext(ctx, `UPDATE public.compute_facility_capacity_domains SET revision=$3,
		operational_watts=$4,unmanaged_watts=$5,actual_managed_watts=$6,evidence_digest=$7,valid_until=$8
		WHERE domain_id=$1 AND kind=$2`, s.DomainID, s.Kind, s.Revision, s.OperationalWatts, s.UnmanagedWatts, s.ActualManagedWatts, digest, s.ValidUntil); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// requireFacilityTelemetryCandidate revalidates the current signed evidence
// against the actual projected budget while its domain lock is held. FIXTURE
// remains an explicit, isolated administrative test mode, never a live source.
// Release intentionally does not call this function.
func requireFacilityTelemetryCandidate(ctx context.Context, tx *sql.Tx, l *facilityLockedDomain) error {
	if l.telemetry.mode == "FIXTURE" {
		return nil
	}
	if err := lockFacilityTelemetrySource(ctx, tx, l); err != nil {
		return err
	}
	var payload, signature []byte
	var sourceID, digest string
	var observedAt, validUntil time.Time
	err := tx.QueryRowContext(ctx, `SELECT source_id,evidence_digest,observed_at,valid_until,payload,signature
		FROM public.compute_facility_telemetry_samples WHERE domain_id=$1 AND kind=$2 AND revision=$3 FOR SHARE`,
		l.snapshot.Domain.ID, l.snapshot.Domain.Kind, l.snapshot.Revision).Scan(&sourceID, &digest, &observedAt, &validUntil, &payload, &signature)
	if errors.Is(err, sql.ErrNoRows) {
		return errFacilityFence
	}
	if err != nil {
		return err
	}
	var envelope struct {
		Sample facility.TelemetrySample `json:"sample"`
	}
	if json.Unmarshal(payload, &envelope) != nil {
		return errFacilityFence
	}
	s := envelope.Sample
	canonical, err := facility.CanonicalTelemetry(s)
	if err != nil || !bytes.Equal(canonical, payload) || !l.telemetry.verifies(s, payload, signature) ||
		s.SourceID != sourceID || digest != telemetryDigest(payload) || l.digest != digest ||
		s.DomainID != l.snapshot.Domain.ID || s.Kind != l.snapshot.Domain.Kind || s.Revision != l.snapshot.Revision ||
		!s.ObservedAt.Equal(observedAt) || !s.ValidUntil.Equal(validUntil) || !s.ValidUntil.Equal(l.validUntil) ||
		s.Quality != facility.TelemetryGood || s.OperationalWatts != l.snapshot.OperationalWatts ||
		!sameWatts(s.UnmanagedWatts, l.snapshot.UnmanagedWatts) || !sameWatts(s.ActualManagedWatts, l.snapshot.ActualManagedWatts) {
		return errFacilityFence
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return err
	}
	if observedAt.After(now) || !now.Before(validUntil) {
		return errFacilityFence
	}
	// The permit must attest to these exact verified bytes, rather than
	// trusting whatever signature is later found at the same revision.
	l.telemetryObservedAt = observedAt.UTC()
	l.telemetrySignatureDigest = telemetryDigest(signature)
	return nil
}

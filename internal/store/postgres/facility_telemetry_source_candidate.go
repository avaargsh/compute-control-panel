package postgres

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"strings"
	"unicode"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
)

// A physical domain lock comes first. The active source row is then locked
// through commit, so a concurrent revocation either wins before verification
// or waits until the exact decision commits. Terminal release deliberately
// never reads/locks this registry.
func lockFacilityTelemetrySource(ctx context.Context, tx *sql.Tx, l *facilityLockedDomain) error {
	if l.telemetry.mode != "SIGNED" {
		return errFacilityFence
	}
	err := tx.QueryRowContext(ctx, `SELECT source_id,public_key,state,enrolled_at
		FROM public.compute_facility_telemetry_sources
		WHERE domain_id=$1 AND kind=$2 AND state='ACTIVE' FOR SHARE`,
		l.snapshot.Domain.ID, l.snapshot.Domain.Kind).
		Scan(&l.telemetry.id, &l.telemetry.key, &l.telemetry.state, &l.telemetry.enrolledAt)
	if errors.Is(err, sql.ErrNoRows) {
		return errFacilityFence
	}
	return err
}

func validFacilityTelemetrySource(domain facility.Domain, sourceID string) bool {
	return outboxLabel(domain.ID) && strings.IndexFunc(domain.ID, unicode.IsControl) == -1 &&
		(domain.Kind == facility.Power || domain.Kind == facility.Cooling) &&
		outboxLabel(sourceID) && strings.IndexFunc(sourceID, unicode.IsControl) == -1
}

// Unmounted administrative candidate; no caller enrollment, private key or
// runtime grant. An exact active enrollment replay is non-actuating. A
// revoked ID or retired key can never return, even under a new source label.
// Rotation requires explicit revoke then register, with a fail-closed gap.
func (r *Repository) registerFacilityTelemetrySourceCandidate(ctx context.Context, domain facility.Domain, sourceID string, publicKey ed25519.PublicKey) (bool, error) {
	if !validFacilityTelemetrySource(domain, sourceID) || len(publicKey) != ed25519.PublicKeySize {
		return false, errFacilityFence
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	l, err := lockFacilityDomain(ctx, tx, facilityDemand{Domain: domain})
	if errors.Is(err, sql.ErrNoRows) {
		return false, errFacilityFence
	}
	if err != nil {
		return false, err
	}
	var key []byte
	var state string
	err = tx.QueryRowContext(ctx, `SELECT public_key,state FROM public.compute_facility_telemetry_sources
		WHERE domain_id=$1 AND kind=$2 AND source_id=$3 FOR SHARE`, domain.ID, domain.Kind, sourceID).Scan(&key, &state)
	if err == nil {
		if state != "ACTIVE" || !bytes.Equal(key, publicKey) || l.telemetry.mode != "SIGNED" {
			return false, errFacilityFence
		}
		return false, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if l.telemetry.mode == "FIXTURE" {
		if _, err := tx.ExecContext(ctx, `UPDATE public.compute_facility_capacity_domains SET telemetry_mode='SIGNED'
			WHERE domain_id=$1 AND kind=$2`, domain.ID, domain.Kind); err != nil {
			return false, err
		}
	} else if l.telemetry.mode != "SIGNED" {
		return false, errFacilityFence
	}
	// All uniqueness conflicts are trust conflicts, not an invitation to
	// replace the active key or bind a retired key under a different ID.
	var inserted string
	err = tx.QueryRowContext(ctx, `INSERT INTO public.compute_facility_telemetry_sources
		(domain_id,kind,source_id,public_key) VALUES($1,$2,$3,$4)
		ON CONFLICT DO NOTHING RETURNING source_id`, domain.ID, domain.Kind, sourceID, []byte(publicKey)).Scan(&inserted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, errFacilityFence
	}
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// Revocation is scoped to an immutable source ID, not "whatever is active".
// Retrying a historical revocation cannot revoke a newly enrolled source.
func (r *Repository) revokeFacilityTelemetrySourceCandidate(ctx context.Context, domain facility.Domain, sourceID string) (bool, error) {
	if !validFacilityTelemetrySource(domain, sourceID) {
		return false, errFacilityFence
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	l, err := lockFacilityDomain(ctx, tx, facilityDemand{Domain: domain})
	if errors.Is(err, sql.ErrNoRows) {
		return false, errFacilityFence
	}
	if err != nil {
		return false, err
	}
	if l.telemetry.mode != "SIGNED" {
		return false, errFacilityFence
	}
	var state string
	err = tx.QueryRowContext(ctx, `SELECT state FROM public.compute_facility_telemetry_sources
		WHERE domain_id=$1 AND kind=$2 AND source_id=$3 FOR UPDATE`, domain.ID, domain.Kind, sourceID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return false, errFacilityFence
	}
	if err != nil {
		return false, err
	}
	if state == "REVOKED" {
		return false, tx.Commit()
	}
	if state != "ACTIVE" {
		return false, errFacilityFence
	}
	if _, err := tx.ExecContext(ctx, `UPDATE public.compute_facility_telemetry_sources SET state='REVOKED'
		WHERE domain_id=$1 AND kind=$2 AND source_id=$3`, domain.ID, domain.Kind, sourceID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

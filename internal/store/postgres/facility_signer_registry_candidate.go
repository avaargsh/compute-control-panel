package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/observation"
)

// lockFacilitySignerRegistryCandidate pins the four independently registered
// key fingerprints in deterministic role order. The verified assessment
// already establishes signature validity against those keys. This checks
// current facility/role authorization, not physical watts or key custody.
// SHARE locks serialize new holds with administrative revocation until
// commit. Always invoke again after downstream capacity waits and writes.
func lockFacilitySignerRegistryCandidate(ctx context.Context, tx *sql.Tx, facilityID string, signers [4]observation.FacilitySignerAttribution) error {
	if ctx == nil || tx == nil || !outboxLabel(facilityID) {
		return errFacilityFence
	}
	roles := [4]string{"power-budget", "power-demand", "cooling-budget", "cooling-demand"}
	type window struct {
		from, until time.Time
	}
	var windows [4]window
	for i, signer := range signers {
		if signer.Role != roles[i] || !outboxLabel(signer.AuthorityID) || !outboxLabel(signer.KeyID) ||
			!validSHA256Digest(signer.PublicKeySHA256) {
			return errFacilityFence
		}
		var fingerprint, evidence string
		var revoked sql.NullTime
		err := tx.QueryRowContext(ctx, `SELECT public_key_sha256,registration_evidence_digest,valid_from,valid_until,revoked_at
			FROM public.compute_facility_signer_keys
			WHERE facility_id=$1 AND role=$2 AND authority_id=$3 AND key_id=$4 FOR SHARE`,
			facilityID, signer.Role, signer.AuthorityID, signer.KeyID).
			Scan(&fingerprint, &evidence, &windows[i].from, &windows[i].until, &revoked)
		if errors.Is(err, sql.ErrNoRows) {
			return errFacilityFence
		}
		if err != nil {
			return err
		}
		if revoked.Valid || fingerprint != signer.PublicKeySHA256 || !validSHA256Digest(evidence) {
			return errFacilityFence
		}
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
		return err
	}
	for _, w := range windows {
		if now.Before(w.from) || !now.Before(w.until) {
			return errFacilityFence
		}
	}
	return nil
}

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
)

// facilityMappingApprovalReceipt is a candidate lock receipt, not an
// admission grant. Its validity must be rechecked after all later waits.
type facilityMappingApprovalReceipt struct {
	digest, authority, evidence string
	approvedAt, validUntil      time.Time
}

// lockFacilityMappingApprovalCandidate reads the independently provisioned
// approval in the caller's transaction. No caller-supplied digest can
// authorize itself. FOR SHARE serializes with administrative revocation.
// This is not mounted on the reservation path; issuance/rotation and the
// final transaction-time recheck are separate prerequisites.
func lockFacilityMappingApprovalCandidate(ctx context.Context, tx *sql.Tx, pin facility.MappingPin, mapping *facility.CanonicalMapping, scopes []facility.ConstraintScope) ([]facility.Domain, facilityMappingApprovalReceipt, error) {
	var receipt facilityMappingApprovalReceipt
	deny := func(err error) ([]facility.Domain, facilityMappingApprovalReceipt, error) {
		return nil, facilityMappingApprovalReceipt{}, err
	}
	if tx == nil || ctx == nil || mapping.Digest() == "" {
		return deny(errFacilityFence)
	}
	var revision, topology string
	var revoked sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT topology_revision,topology_digest,mapping_digest,authority_id,
		approval_evidence_digest,approved_at,valid_until,revoked_at
		FROM public.compute_facility_mapping_approvals WHERE facility_id=$1 FOR SHARE`, pin.FacilityID).
		Scan(&revision, &topology, &receipt.digest, &receipt.authority, &receipt.evidence,
			&receipt.approvedAt, &receipt.validUntil, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return deny(errFacilityFence)
	}
	if err != nil {
		return deny(err)
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
		return deny(err)
	}
	if revoked.Valid || revision != pin.TopologyRevision || topology != pin.TopologyDigest ||
		now.Before(receipt.approvedAt) || !now.Before(receipt.validUntil) {
		return deny(errFacilityFence)
	}
	domains, err := mapping.ResolveApproved(pin, receipt.digest, scopes)
	if err != nil {
		return deny(errFacilityFence)
	}
	return domains, receipt, nil
}

// recheckFacilityMappingApprovalCandidate must run in the SAME transaction
// after later capacity/topology locks and immediately before new writes.
// Re-read the locked approval using database time and require the identical
// receipt. This is a rehearsal helper, not yet a mounted reservation gate.
func recheckFacilityMappingApprovalCandidate(ctx context.Context, tx *sql.Tx, pin facility.MappingPin, mapping *facility.CanonicalMapping, scopes []facility.ConstraintScope, expected facilityMappingApprovalReceipt) error {
	_, current, err := lockFacilityMappingApprovalCandidate(ctx, tx, pin, mapping, scopes)
	if err != nil {
		return err
	}
	if current.digest != expected.digest || current.authority != expected.authority || current.evidence != expected.evidence ||
		!current.approvedAt.Equal(expected.approvedAt) || !current.validUntil.Equal(expected.validUntil) {
		return errFacilityFence
	}
	return nil
}

package provider

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// DRARecordedReceiptReference identifies one immutable receipt through an
// independently selected controller route. Neither the receipt nor an
// external caller may choose the tenant/provider/allocation or namespace.
type DRARecordedReceiptReference struct {
	TenantID     string
	ProviderID   string
	AllocationID string
	ClusterID    string
	Namespace    string
	SourceID     string
	EventID      string
}

// RecoverRecordedDRAUnprepare loads a recorded envelope after a process
// restart, authenticates the independently registered signer at database
// time and returns the original receipt for fresh evidence correlation.
// This is not a release authorization: the consumer MUST reconstruct live
// Kubernetes evidence and recheck the journal, source locks and current
// generation in its own release transaction. No new grant or effect occurs.
func (j *DRAUnprepareReceiptJournal) RecoverRecordedDRAUnprepare(ctx context.Context, ref DRARecordedReceiptReference) (SignedDRAUnprepare, *DRAUnprepareVerifier, time.Time, error) {
	var zero SignedDRAUnprepare
	if j == nil || j.db == nil || !j.restricted {
		return zero, nil, time.Time{}, ErrDRAReceiptJournalRole
	}
	if ctx == nil || !validDRAIdentity(ref.TenantID) || !validDRAIdentity(ref.ProviderID) ||
		!validDRAIdentity(ref.AllocationID) || !validDRAIdentity(ref.ClusterID) ||
		!validKubeName(ref.Namespace) || !validDRAIdentity(ref.SourceID) || !validDRAIdentity(ref.EventID) {
		return zero, nil, time.Time{}, ErrDRAReceiptSourceUntrusted
	}
	record, err := j.readRecordedDRAUnprepare(ctx, ref)
	if err != nil {
		return zero, nil, time.Time{}, err
	}
	signed := SignedDRAUnprepare{Event: record.Event, Signature: record.Signature}
	providerID, verifier, now, err := j.ResolveRegisteredDRAUnprepareVerifier(ctx, ref.TenantID, signed.Event)
	if err != nil {
		return zero, nil, time.Time{}, err
	}
	if providerID != ref.ProviderID || verifier.VerifySignedEnvelope(signed, now) != nil ||
		record.KeySHA256 != draJournalDigest("", verifier.authority.PublicKey) ||
		record.PayloadSHA256 != draJournalDigest("", draUnprepareSigningBytes(signed.Event)) {
		return zero, nil, time.Time{}, ErrDRAReceiptSourceUntrusted
	}
	return signed, verifier, now, nil
}

func (j *DRAUnprepareReceiptJournal) readRecordedDRAUnprepare(ctx context.Context, ref DRARecordedReceiptReference) (draReceiptJournalRecord, error) {
	var zero draReceiptJournalRecord
	tx, err := j.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true})
	if err != nil {
		return zero, fmt.Errorf("%w: begin receipt recovery: %v", ErrDRAReceiptJournalUnavailable, err)
	}
	defer tx.Rollback()
	if err := verifyDRAJournalSchema(ctx, tx); err != nil {
		return zero, err
	}
	if err := verifyDRAJournalRole(ctx, tx); err != nil {
		return zero, err
	}
	const scope = `FROM public.dra_unprepare_receipt_journal
		WHERE tenant_id=$1 AND provider_id=$2 AND allocation_id=$3
		AND cluster_id=$4 AND source_id=$5 AND event_id=$6
		AND record_payload->'event'->>'claim_namespace'=$7`
	identity := []any{ref.TenantID, ref.ProviderID, ref.AllocationID, ref.ClusterID, ref.SourceID, ref.EventID, ref.Namespace}
	var raw []byte
	var digest string
	err = tx.QueryRowContext(ctx, "SELECT record_payload,record_digest "+scope, identity...).Scan(&raw, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return zero, ErrDRAReceiptNotRecorded
	}
	if err != nil {
		return zero, fmt.Errorf("%w: read scoped receipt: %v", ErrDRAReceiptJournalUnavailable, err)
	}
	var record draReceiptJournalRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return zero, ErrDRAReceiptNotRecorded
	}
	canonical, err := json.Marshal(record)
	if err != nil || digest != draJournalDigest("CCP:DRA:journal-record:v1\n", canonical) {
		return zero, ErrDRAReceiptNotRecorded
	}
	r, e := record.Release, record.Event
	if r.TenantID != ref.TenantID || r.ProviderID != ref.ProviderID || r.AllocationID != ref.AllocationID ||
		e.ClusterID != ref.ClusterID || e.SourceID != ref.SourceID || e.EventID != ref.EventID ||
		e.ClaimNamespace != ref.Namespace || r.Pod.UID != e.PodUID || r.Claim.UID != e.ClaimUID ||
		r.Claim.Namespace != e.ClaimNamespace || r.Claim.Name != e.ClaimName || r.Device != e.AllocatedDevice {
		return zero, ErrDRAReceiptNotRecorded
	}
	deviceJSON, err := json.Marshal(e.AllocatedDevice)
	if err != nil {
		return zero, ErrDRAReceiptNotRecorded
	}
	// JSONB equality also detects unrecognized fields that Go's decoder
	// would otherwise discard. Match the indexed metadata and event epoch
	// exactly using the same PostgreSQL time encoding as the original INSERT.
	args := append(identity, canonical, e.Driver, e.ClaimUID, e.PodUID,
		e.AllocatedClaimResourceVersion, draJournalDigest("CCP:DRA:device-epoch:v1\n", deviceJSON), e.CompletedAt)
	var exact bool
	err = tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 "+scope+`
		AND record_payload=$8::jsonb AND driver=$9 AND claim_uid=$10 AND pod_uid=$11
		AND allocated_claim_resource_version=$12 AND device_digest=$13 AND completed_at=$14)`, args...).Scan(&exact)
	if err != nil {
		return zero, fmt.Errorf("%w: cross-check scoped receipt: %v", ErrDRAReceiptJournalUnavailable, err)
	}
	if !exact {
		return zero, ErrDRAReceiptNotRecorded
	}
	if err := tx.Commit(); err != nil {
		return zero, fmt.Errorf("%w: complete receipt recovery read: %v", ErrDRAReceiptJournalUnavailable, err)
	}
	return record, nil
}

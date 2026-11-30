package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

// Queue history is structural evidence only. The caller must authenticate the
// historical collector, queue mapping and transport independently.
func queueHistoryMatchesSnapshot(s KueuePreDeleteDRASnapshot, q KueueQueueBindingEvidence) bool {
	j := q.Job
	stage, err := AssessKueueJobObservation(j)
	return err == nil && stage == KueuePodPlaced && q.Stage == stage &&
		validPreviousKueueReservation(q) && !strings.ContainsRune(q.ClusterQueue.ResourceVersion, 0) &&
		j.TenantID == s.TenantID && j.WorkloadID == s.WorkloadID &&
		j.DesiredGeneration == s.CreateGeneration &&
		j.Job == s.Job && j.KueueWorkload == s.KueueWorkload && j.Pod == s.Pod &&
		j.PodNodeName == s.NodeName
}

func queueHistoryDigest(snapshotDigest string, q KueueQueueBindingEvidence) (string, error) {
	raw, err := json.Marshal(struct {
		SnapshotDigest string
		Queue          KueueQueueBindingEvidence
	}{snapshotDigest, q})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func verifyQueueHistorySnapshot(ctx context.Context, tx *sql.Tx, supplied KueuePreDeleteDRASnapshot) (KueuePreDeleteDRASnapshot, error) {
	if supplied.Digest == "" || supplied.Digest != kueuePreDeleteSnapshotDigest(supplied) ||
		!validKubeName(supplied.Namespace) || supplied.TenantID == "" || supplied.DeleteOperationID == "" {
		return KueuePreDeleteDRASnapshot{}, ErrInvalidPreDeleteDRASnapshot
	}
	stored, ok, err := queryKueuePreDeleteSnapshot(ctx, tx, selectKueuePreDeleteSnapshotSQL,
		supplied.Namespace, supplied.TenantID, supplied.DeleteOperationID)
	if err != nil {
		return KueuePreDeleteDRASnapshot{}, err
	}
	if !ok || stored.Digest != supplied.Digest {
		return KueuePreDeleteDRASnapshot{}, ErrOperationConflict
	}
	return stored, nil
}

func readQueueHistory(ctx context.Context, tx *sql.Tx, s KueuePreDeleteDRASnapshot) (KueueQueueBindingEvidence, bool, error) {
	var zero KueueQueueBindingEvidence
	var raw []byte
	var snapshotDigest, digest string
	err := tx.QueryRowContext(ctx, `SELECT snapshot_digest, queue_evidence, evidence_digest
		FROM public.kueue_pre_delete_queue_history
		WHERE namespace=$1 AND tenant_id=$2 AND delete_operation_id=$3`,
		s.Namespace, s.TenantID, s.DeleteOperationID).Scan(&snapshotDigest, &raw, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return zero, false, nil
	}
	if err != nil {
		return zero, false, err
	}
	var q KueueQueueBindingEvidence
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&q); err != nil {
		return zero, false, ErrInvalidKueueObservation
	}
	want, err := queueHistoryDigest(s.Digest, q)
	if err != nil || snapshotDigest != s.Digest || digest != want || !queueHistoryMatchesSnapshot(s, q) {
		return zero, false, ErrInvalidKueueObservation
	}
	return q, true, nil
}

// GetPreDeleteQueueHistory checks the durable snapshot and digest before
// returning historical facts. Missing companion history is not synthesized.
func (s *PostgresKueueJobBindingStore) GetPreDeleteQueueHistory(ctx context.Context, pin KueuePreDeleteDRASnapshot) (KueueQueueBindingEvidence, bool, error) {
	var zero KueueQueueBindingEvidence
	if s.usable() != nil || ctx == nil {
		return zero, false, ErrInvalidKueueObservation
	}
	ctx, cancel := context.WithTimeout(ctx, kueueBindingQueryTimeout)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return zero, false, err
	}
	defer tx.Rollback()
	stored, err := verifyQueueHistorySnapshot(ctx, tx, pin)
	if err != nil {
		return zero, false, err
	}
	q, ok, err := readQueueHistory(ctx, tx, stored)
	if err != nil {
		return zero, false, err
	}
	if err := tx.Commit(); err != nil {
		return zero, false, err
	}
	return q, ok, nil
}

// PutPreDeleteQueueHistory serializes with DELETE intent on the CREATE pin.
// Identical history may be replayed after DELETE; new history may not.
// No Kubernetes or external provider I/O occurs inside this transaction.
func (s *PostgresKueueJobBindingStore) PutPreDeleteQueueHistory(ctx context.Context, pin KueuePreDeleteDRASnapshot, q KueueQueueBindingEvidence) error {
	if s.usable() != nil || ctx == nil {
		return ErrInvalidKueueObservation
	}
	ctx, cancel := context.WithTimeout(ctx, kueueBindingQueryTimeout)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stored, err := verifyQueueHistorySnapshot(ctx, tx, pin)
	if err != nil {
		return err
	}
	create, ok, err := queryKueueCreatePin(ctx, tx, selectKueueCreatePinSQL+" FOR UPDATE",
		stored.Namespace, stored.TenantID, stored.CreateOperationID)
	if err != nil {
		return err
	}
	if !ok || create.Name != stored.Job.Name || create.UID != stored.Job.UID ||
		create.Request.WorkloadID != stored.WorkloadID || create.Request.ProviderID != stored.ProviderID ||
		create.Request.DesiredGeneration != stored.CreateGeneration || !queueHistoryMatchesSnapshot(stored, q) {
		return ErrOperationConflict
	}
	old, found, err := readQueueHistory(ctx, tx, stored)
	if err != nil {
		return err
	}
	if found {
		if old != q {
			return ErrOperationConflict
		}
		return tx.Commit()
	}
	raw, err := json.Marshal(q)
	if err != nil {
		return err
	}
	digest, err := queueHistoryDigest(stored.Digest, q)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO public.kueue_pre_delete_queue_history
		(namespace,tenant_id,delete_operation_id,snapshot_digest,queue_evidence,evidence_digest)
		VALUES($1,$2,$3,$4,$5::jsonb,$6)`, stored.Namespace, stored.TenantID,
		stored.DeleteOperationID, stored.Digest, raw, digest); err != nil {
		return err
	}
	return tx.Commit()
}

// RequirePreDeleteQueueHistory checks the exact DELETE target, stored CREATE
// pin and immutable queue history before a caller attempts deletion. This
// optional structural preflight is not a dispatch permit or release proof.
// The tombstone insertion guard still owns serialization with capture.
func (s *PostgresKueueJobBindingStore) RequirePreDeleteQueueHistory(ctx context.Context, namespace string, req Request, templateName string) error {
	if s.usable() != nil || ctx == nil || !validKubeName(namespace) || !validKubeName(templateName) ||
		req.Validate() != nil || req.Kind != operation.Delete {
		return ErrInvalidKueueObservation
	}
	ctx, cancel := context.WithTimeout(ctx, kueueBindingQueryTimeout)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	snapshot, found, err := queryKueuePreDeleteSnapshot(ctx, tx, selectKueuePreDeleteSnapshotSQL,
		namespace, req.TenantID, req.OperationID)
	if err != nil {
		return err
	}
	if !found || snapshot.ClaimTemplateName != templateName {
		return ErrPreDeleteDRASnapshotRequired
	}
	pin, found, err := queryKueueCreatePin(ctx, tx, selectKueueCreatePinSQL,
		namespace, req.TenantID, snapshot.CreateOperationID)
	if err != nil {
		return err
	}
	if !found {
		return ErrPreDeleteDRASnapshotRequired
	}
	validated, err := validateKueuePreDeleteDRASnapshot(namespace, req, pin, snapshot)
	if err != nil || validated.Digest != snapshot.Digest {
		return ErrPreDeleteDRASnapshotRequired
	}
	if _, found, err := readQueueHistory(ctx, tx, snapshot); err != nil {
		return err
	} else if !found {
		return ErrPreDeleteDRASnapshotRequired
	}
	return tx.Commit()
}

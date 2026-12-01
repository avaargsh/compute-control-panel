package provider

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/jackc/pgx/v5/pgconn"
)

const kueueBindingQueryTimeout = 10 * time.Second

const kueueCreatePinColumns = `
	namespace, tenant_id, operation_id, job_name, job_uid,
	workload_id, provider_id, idempotency_key, request_digest,
	desired_generation, operation_kind, target_resource_id, target_resource_uid`

const selectKueueCreatePinSQL = `
	SELECT ` + kueueCreatePinColumns + `
	FROM public.kueue_job_create_pins
	WHERE namespace = $1 AND tenant_id = $2 AND operation_id = $3`

const selectKueueCreatePinByJobSQL = `
	SELECT ` + kueueCreatePinColumns + `
	FROM public.kueue_job_create_pins
	WHERE namespace = $1 AND tenant_id = $2 AND job_name = $3`

const insertKueueCreatePinSQL = `
	INSERT INTO public.kueue_job_create_pins (` + kueueCreatePinColumns + `)
	VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`

const kueueDeleteTombstoneColumns = kueueCreatePinColumns + `, acknowledged`

const selectKueueDeleteTombstoneSQL = `
	SELECT ` + kueueDeleteTombstoneColumns + `
	FROM public.kueue_job_delete_tombstones
	WHERE namespace = $1 AND tenant_id = $2 AND operation_id = $3`

const insertKueueDeleteTombstoneSQL = `
	INSERT INTO public.kueue_job_delete_tombstones (` + kueueDeleteTombstoneColumns + `)
	VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`

const acknowledgeKueueDeleteTombstoneSQL = `
	UPDATE public.kueue_job_delete_tombstones
	SET acknowledged = TRUE, updated_at = pg_catalog.clock_timestamp()
	WHERE namespace = $1 AND tenant_id = $2 AND operation_id = $3
	  AND acknowledged = FALSE`

const kueuePreDeleteSnapshotColumns = `
	namespace, tenant_id, delete_operation_id, create_operation_id,
	workload_id, provider_id, create_generation, delete_generation,
	job_name, job_uid, job_resource_version,
	kueue_workload_name, kueue_workload_uid, kueue_workload_resource_version,
	pod_name, pod_uid, pod_resource_version, node_name,
	claim_name, claim_uid, claim_resource_version, claim_template_name,
	pod_claim_alias, consumer_container, devices, source, adapter_version,
	observed_at, snapshot_digest`

const selectKueuePreDeleteSnapshotSQL = `
	SELECT ` + kueuePreDeleteSnapshotColumns + `
	FROM public.kueue_job_pre_delete_dra_snapshots
	WHERE namespace = $1 AND tenant_id = $2 AND delete_operation_id = $3`

const insertKueuePreDeleteSnapshotSQL = `
	INSERT INTO public.kueue_job_pre_delete_dra_snapshots (` + kueuePreDeleteSnapshotColumns + `)
	VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29)`

// PostgresKueueJobBindingStore is the PostgreSQL KueueJobBindingStore.
// A later process loads the same CREATE pin and DELETE tombstone by opening
// a new connection to this database. A missing row is not a stored record.
// Any database error is returned so the adapter fails closed instead of
// treating the read as absent, OPERATION_NOT_APPLIED_FINAL, or TARGET_ABSENT.
//
// CREATE pins and DELETE tombstones are migration 0014; immutable pre-delete
// DRA snapshots are migration 0025. They are not
// compute_operations.provider_resource_uid, Allocation RELEASED, or Kueue
// quota release. desired_generation is a BIGINT, matching the operation
// schema; a value above math.MaxInt64 is returned as an error.
type PostgresKueueJobBindingStore struct {
	db *sql.DB
}

// NewPostgresKueueJobBindingStore reads and writes the migration 0014 tables
// through db. The caller opens db, registers the PostgreSQL driver, and
// closes db. A nil database is rejected.
func NewPostgresKueueJobBindingStore(db *sql.DB) (*PostgresKueueJobBindingStore, error) {
	if db == nil {
		return nil, ErrInvalidKueueObservation
	}
	return &PostgresKueueJobBindingStore{db: db}, nil
}

func (s *PostgresKueueJobBindingStore) usable() error {
	if s == nil || s.db == nil {
		return ErrInvalidKueueObservation
	}
	return nil
}

// GetCreatePin returns the stored pin. A missing row is false with a nil
// error. A database error is returned and is not reported as a missing row.
func (s *PostgresKueueJobBindingStore) GetCreatePin(namespace string, req Request) (KueueCreatePin, bool, error) {
	return s.GetCreatePinContext(context.Background(), namespace, req)
}

// GetCreatePinContext inherits the caller deadline and also caps each SQL read.
func (s *PostgresKueueJobBindingStore) GetCreatePinContext(ctx context.Context, namespace string, req Request) (KueueCreatePin, bool, error) {
	if err := s.usable(); err != nil || !validKubeName(namespace) {
		return KueueCreatePin{}, false, ErrInvalidKueueObservation
	}
	if err := ctx.Err(); err != nil {
		return KueueCreatePin{}, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, kueueBindingQueryTimeout)
	defer cancel()
	pin, ok, err := queryKueueCreatePin(ctx, s.db, selectKueueCreatePinSQL, namespace, req.TenantID, req.OperationID)
	if err != nil {
		return KueueCreatePin{}, false, fmt.Errorf("read kueue create pin: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return KueueCreatePin{}, false, err
	}
	return pin, ok, nil
}

// GetCreatePinByJob resolves the immutable CREATE pin by unique namespace/Job name.
func (s *PostgresKueueJobBindingStore) GetCreatePinByJob(namespace, tenantID, jobName string) (KueueCreatePin, bool, error) {
	if err := s.usable(); err != nil || !validKubeName(namespace) || tenantID == "" ||
		tenantID != strings.TrimSpace(tenantID) || !validKubeName(jobName) {
		return KueueCreatePin{}, false, ErrInvalidKueueObservation
	}
	ctx, cancel := context.WithTimeout(context.Background(), kueueBindingQueryTimeout)
	defer cancel()
	pin, ok, err := queryKueueCreatePinByJob(ctx, s.db, selectKueueCreatePinByJobSQL, namespace, tenantID, jobName)
	if err != nil {
		return KueueCreatePin{}, false, fmt.Errorf("read kueue create pin by Job: %w", err)
	}
	return pin, ok, nil
}

// PutCreatePin stores a pin. An identical pin is idempotent. A different UID,
// name, or request fingerprint for the same namespace and operation conflicts.
func (s *PostgresKueueJobBindingStore) PutCreatePin(namespace string, req Request, name, uid string) error {
	if err := s.usable(); err != nil || !validKubeName(namespace) || !validKubeName(name) || !acceptableJobUID(uid) {
		return ErrInvalidKueueObservation
	}
	generation, err := kueueBindingGeneration(req.DesiredGeneration)
	if err != nil {
		return err
	}
	var last error
	for attempt := 0; attempt < 2; attempt++ {
		last = s.putCreatePinOnce(namespace, req, name, uid, generation)
		if !postgresUniqueViolation(last) {
			return last
		}
	}
	// After a retry, a uniqueness error means another operation owns the
	// namespace/Job name (or a conflicting operation key). Preserve the
	// same fail-closed contract as MemoryKueueJobBindingStore.
	return ErrOperationConflict
}

func (s *PostgresKueueJobBindingStore) putCreatePinOnce(namespace string, req Request, name, uid string, generation int64) error {
	ctx, cancel := context.WithTimeout(context.Background(), kueueBindingQueryTimeout)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	pin, ok, err := queryKueueCreatePin(ctx, tx, selectKueueCreatePinSQL+" FOR UPDATE", namespace, req.TenantID, req.OperationID)
	if err != nil {
		return err
	}
	if ok {
		if !sameStoredCreatePin(namespace, name, uid, req, pin) {
			return ErrOperationConflict
		}
		return tx.Commit()
	}
	_, err = tx.ExecContext(ctx, insertKueueCreatePinSQL,
		namespace, req.TenantID, req.OperationID, name, uid,
		req.WorkloadID, req.ProviderID, req.IdempotencyKey, req.RequestDigest,
		generation, string(req.Kind), req.TargetResourceID, req.TargetResourceUID,
	)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// GetDeleteTombstone returns the stored tombstone. A missing row is false
// with a nil error. A database error is returned and is not a missing row.
func (s *PostgresKueueJobBindingStore) GetDeleteTombstone(namespace string, req Request) (KueueDeleteTombstone, bool, error) {
	if err := s.usable(); err != nil || !validKubeName(namespace) {
		return KueueDeleteTombstone{}, false, ErrInvalidKueueObservation
	}
	ctx, cancel := context.WithTimeout(context.Background(), kueueBindingQueryTimeout)
	defer cancel()
	tomb, ok, err := queryKueueDeleteTombstone(ctx, s.db, selectKueueDeleteTombstoneSQL, namespace, req.TenantID, req.OperationID)
	if err != nil {
		return KueueDeleteTombstone{}, false, fmt.Errorf("read kueue delete tombstone: %w", err)
	}
	return tomb, ok, nil
}

// PutDeleteTombstone stores a DELETE intent. Once acknowledged, the tombstone
// stays acknowledged. A different UID, name, or request fingerprint conflicts.
func (s *PostgresKueueJobBindingStore) PutDeleteTombstone(namespace string, req Request, name, uid string, acknowledged bool) error {
	if err := s.usable(); err != nil || !validKubeName(namespace) || !validKubeName(name) || !acceptableJobUID(uid) ||
		req.Validate() != nil || req.Kind != operation.Delete {
		return ErrInvalidKueueObservation
	}
	if req.TargetResourceID != namespace+"/"+name || req.TargetResourceUID != uid {
		return ErrOperationConflict
	}
	generation, err := kueueBindingGeneration(req.DesiredGeneration)
	if err != nil {
		return err
	}
	var last error
	for attempt := 0; attempt < 2; attempt++ {
		last = s.putDeleteTombstoneOnce(namespace, req, name, uid, generation, acknowledged)
		if !postgresUniqueViolation(last) {
			return last
		}
	}
	return fmt.Errorf("write kueue delete tombstone: %w", last)
}

func (s *PostgresKueueJobBindingStore) putDeleteTombstoneOnce(namespace string, req Request, name, uid string, generation int64, acknowledged bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), kueueBindingQueryTimeout)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// Snapshot capture and DELETE intent serialize on the immutable CREATE pin.
	// A snapshot can only be inserted before this transaction creates the
	// tombstone; a tombstone winner makes a missing snapshot permanently late.
	pin, pinned, err := queryKueueCreatePinByJob(ctx, tx, selectKueueCreatePinByJobSQL+" FOR UPDATE", namespace, req.TenantID, name)
	if err != nil {
		return err
	}
	if pinned && (pin.UID != uid || pin.Request.WorkloadID != req.WorkloadID || pin.Request.ProviderID != req.ProviderID) {
		return ErrOperationConflict
	}

	tomb, ok, err := queryKueueDeleteTombstone(ctx, tx, selectKueueDeleteTombstoneSQL+" FOR UPDATE", namespace, req.TenantID, req.OperationID)
	if err != nil {
		return err
	}
	if ok {
		if !sameStoredDeleteTombstone(namespace, name, uid, req, tomb) {
			return ErrOperationConflict
		}
		if tomb.Acknowledged || !acknowledged {
			return tx.Commit()
		}
		result, err := tx.ExecContext(ctx, acknowledgeKueueDeleteTombstoneSQL, namespace, req.TenantID, req.OperationID)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("kueue delete tombstone acknowledgement was not stored")
		}
		return tx.Commit()
	}
	_, err = tx.ExecContext(ctx, insertKueueDeleteTombstoneSQL,
		namespace, req.TenantID, req.OperationID, name, uid,
		req.WorkloadID, req.ProviderID, req.IdempotencyKey, req.RequestDigest,
		generation, string(req.Kind), req.TargetResourceID, req.TargetResourceUID,
		acknowledged,
	)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// PutPreDeleteDRASnapshot stores one immutable snapshot before the matching
// DELETE tombstone. Both writers lock the same CREATE pin row, so concurrent
// capture and DELETE intent have a deterministic winner.
func (s *PostgresKueueJobBindingStore) PutPreDeleteDRASnapshot(
	namespace string, req Request, snapshot KueuePreDeleteDRASnapshot,
) (KueuePreDeleteDRASnapshot, error) {
	if err := s.usable(); err != nil || !validKubeName(namespace) {
		return KueuePreDeleteDRASnapshot{}, ErrInvalidKueueObservation
	}
	ctx, cancel := context.WithTimeout(context.Background(), kueueBindingQueryTimeout)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return KueuePreDeleteDRASnapshot{}, err
	}
	defer func() { _ = tx.Rollback() }()

	pin, ok, err := queryKueueCreatePinByJob(ctx, tx, selectKueueCreatePinByJobSQL+" FOR UPDATE", namespace, req.TenantID, snapshot.Job.Name)
	if err != nil {
		return KueuePreDeleteDRASnapshot{}, err
	}
	if !ok {
		return KueuePreDeleteDRASnapshot{}, ErrOperationConflict
	}
	canonical, err := validateKueuePreDeleteDRASnapshot(namespace, req, pin, snapshot)
	if err != nil {
		return KueuePreDeleteDRASnapshot{}, err
	}
	previous, exists, err := queryKueuePreDeleteSnapshot(ctx, tx, selectKueuePreDeleteSnapshotSQL,
		namespace, req.TenantID, req.OperationID)
	if err != nil {
		return KueuePreDeleteDRASnapshot{}, err
	}
	if exists {
		if previous.Digest != canonical.Digest {
			return KueuePreDeleteDRASnapshot{}, ErrOperationConflict
		}
		if err := tx.Commit(); err != nil {
			return KueuePreDeleteDRASnapshot{}, err
		}
		return previous, nil
	}
	var hasTombstone bool
	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM public.kueue_job_delete_tombstones
			WHERE namespace=$1 AND ((tenant_id=$2 AND operation_id=$3) OR (job_name=$4 AND job_uid=$5))
		)`, namespace, req.TenantID, req.OperationID, pin.Name, pin.UID).Scan(&hasTombstone)
	if err != nil {
		return KueuePreDeleteDRASnapshot{}, err
	}
	if hasTombstone {
		return KueuePreDeleteDRASnapshot{}, ErrOperationConflict
	}
	createGeneration, err := kueueBindingGeneration(canonical.CreateGeneration)
	if err != nil {
		return KueuePreDeleteDRASnapshot{}, err
	}
	deleteGeneration, err := kueueBindingGeneration(canonical.DeleteGeneration)
	if err != nil {
		return KueuePreDeleteDRASnapshot{}, err
	}
	devices, err := json.Marshal(canonical.Devices)
	if err != nil {
		return KueuePreDeleteDRASnapshot{}, ErrInvalidPreDeleteDRASnapshot
	}
	_, err = tx.ExecContext(ctx, insertKueuePreDeleteSnapshotSQL,
		canonical.Namespace, canonical.TenantID, canonical.DeleteOperationID, canonical.CreateOperationID,
		canonical.WorkloadID, canonical.ProviderID, createGeneration, deleteGeneration,
		canonical.Job.Name, canonical.Job.UID, canonical.Job.ResourceVersion,
		canonical.KueueWorkload.Name, canonical.KueueWorkload.UID, canonical.KueueWorkload.ResourceVersion,
		canonical.Pod.Name, canonical.Pod.UID, canonical.Pod.ResourceVersion, canonical.NodeName,
		canonical.Claim.Name, canonical.Claim.UID, canonical.Claim.ResourceVersion, canonical.ClaimTemplateName,
		canonical.PodClaimAlias, canonical.ConsumerContainer, devices, canonical.Source, canonical.AdapterVersion,
		canonical.ObservedAt, canonical.Digest,
	)
	if err != nil {
		if postgresUniqueViolation(err) {
			return KueuePreDeleteDRASnapshot{}, ErrOperationConflict
		}
		return KueuePreDeleteDRASnapshot{}, err
	}
	if err := tx.Commit(); err != nil {
		return KueuePreDeleteDRASnapshot{}, err
	}
	return canonical, nil
}

func (s *PostgresKueueJobBindingStore) GetPreDeleteDRASnapshot(
	namespace string, req Request,
) (KueuePreDeleteDRASnapshot, bool, error) {
	if err := s.usable(); err != nil || !validKubeName(namespace) ||
		req.Validate() != nil || req.Kind != operation.Delete {
		return KueuePreDeleteDRASnapshot{}, false, ErrInvalidKueueObservation
	}
	ctx, cancel := context.WithTimeout(context.Background(), kueueBindingQueryTimeout)
	defer cancel()
	snapshot, ok, err := queryKueuePreDeleteSnapshot(ctx, s.db, selectKueuePreDeleteSnapshotSQL,
		namespace, req.TenantID, req.OperationID)
	if err != nil {
		return KueuePreDeleteDRASnapshot{}, false, fmt.Errorf("read pre-delete DRA snapshot: %w", err)
	}
	return snapshot, ok, nil
}

// CreatePinUID returns the trusted UID recorded for a Job name in this
// namespace. It does not read Kubernetes. Distinct UIDs for that name are an
// error so the caller does not pick one. A missing name is false with a nil
// error. A database error is returned.
func (s *PostgresKueueJobBindingStore) CreatePinUID(namespace, jobName string) (string, bool, error) {
	if err := s.usable(); err != nil || !validKubeName(namespace) || !validKubeName(jobName) {
		return "", false, ErrInvalidKueueObservation
	}
	ctx, cancel := context.WithTimeout(context.Background(), kueueBindingQueryTimeout)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, `
		SELECT job_uid FROM public.kueue_job_create_pins
		WHERE namespace = $1 AND job_name = $2`, namespace, jobName)
	if err != nil {
		return "", false, fmt.Errorf("read kueue create pin uid: %w", err)
	}
	defer rows.Close()
	var uid string
	found := false
	for rows.Next() {
		var next string
		if err := rows.Scan(&next); err != nil {
			return "", false, fmt.Errorf("read kueue create pin uid: %w", err)
		}
		if !found {
			uid = next
			found = true
			continue
		}
		if next != uid {
			return "", false, fmt.Errorf("ambiguous kueue create pin for namespace %s job %s", namespace, jobName)
		}
	}
	if err := rows.Err(); err != nil {
		return "", false, fmt.Errorf("read kueue create pin uid: %w", err)
	}
	if !found {
		return "", false, nil
	}
	return uid, true, nil
}

type rowQuery interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func queryKueueCreatePin(ctx context.Context, q rowQuery, query, namespace, tenantID, operationID string) (KueueCreatePin, bool, error) {
	pin, err := scanKueueCreatePin(q.QueryRowContext(ctx, query, namespace, tenantID, operationID))
	if errors.Is(err, sql.ErrNoRows) {
		return KueueCreatePin{}, false, nil
	}
	if err != nil {
		return KueueCreatePin{}, false, err
	}
	return pin, true, nil
}

func queryKueueCreatePinByJob(ctx context.Context, q rowQuery, query, namespace, tenantID, jobName string) (KueueCreatePin, bool, error) {
	pin, err := scanKueueCreatePin(q.QueryRowContext(ctx, query, namespace, tenantID, jobName))
	if errors.Is(err, sql.ErrNoRows) {
		return KueueCreatePin{}, false, nil
	}
	if err != nil {
		return KueueCreatePin{}, false, err
	}
	return pin, true, nil
}

func queryKueuePreDeleteSnapshot(ctx context.Context, q rowQuery, query, namespace, tenantID, deleteOperationID string) (KueuePreDeleteDRASnapshot, bool, error) {
	snapshot, err := scanKueuePreDeleteSnapshot(q.QueryRowContext(ctx, query, namespace, tenantID, deleteOperationID))
	if errors.Is(err, sql.ErrNoRows) {
		return KueuePreDeleteDRASnapshot{}, false, nil
	}
	if err != nil {
		return KueuePreDeleteDRASnapshot{}, false, err
	}
	return snapshot, true, nil
}

func queryKueueDeleteTombstone(ctx context.Context, q rowQuery, query, namespace, tenantID, operationID string) (KueueDeleteTombstone, bool, error) {
	tomb, err := scanKueueDeleteTombstone(q.QueryRowContext(ctx, query, namespace, tenantID, operationID))
	if errors.Is(err, sql.ErrNoRows) {
		return KueueDeleteTombstone{}, false, nil
	}
	if err != nil {
		return KueueDeleteTombstone{}, false, err
	}
	return tomb, true, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanKueueCreatePin(row rowScanner) (KueueCreatePin, error) {
	var pin KueueCreatePin
	var generation int64
	var kind string
	err := row.Scan(
		&pin.Namespace, &pin.Request.TenantID, &pin.Request.OperationID,
		&pin.Name, &pin.UID,
		&pin.Request.WorkloadID, &pin.Request.ProviderID, &pin.Request.IdempotencyKey,
		&pin.Request.RequestDigest, &generation, &kind,
		&pin.Request.TargetResourceID, &pin.Request.TargetResourceUID,
	)
	if err != nil {
		return KueueCreatePin{}, err
	}
	if generation < 0 {
		return KueueCreatePin{}, errors.New("kueue create pin desired generation is corrupt")
	}
	pin.Request.DesiredGeneration = uint64(generation)
	pin.Request.Kind = operation.Kind(kind)
	return pin, nil
}

func scanKueuePreDeleteSnapshot(row rowScanner) (KueuePreDeleteDRASnapshot, error) {
	var snapshot KueuePreDeleteDRASnapshot
	var createGeneration, deleteGeneration int64
	var devices []byte
	err := row.Scan(
		&snapshot.Namespace, &snapshot.TenantID, &snapshot.DeleteOperationID, &snapshot.CreateOperationID,
		&snapshot.WorkloadID, &snapshot.ProviderID, &createGeneration, &deleteGeneration,
		&snapshot.Job.Name, &snapshot.Job.UID, &snapshot.Job.ResourceVersion,
		&snapshot.KueueWorkload.Name, &snapshot.KueueWorkload.UID, &snapshot.KueueWorkload.ResourceVersion,
		&snapshot.Pod.Name, &snapshot.Pod.UID, &snapshot.Pod.ResourceVersion, &snapshot.NodeName,
		&snapshot.Claim.Name, &snapshot.Claim.UID, &snapshot.Claim.ResourceVersion, &snapshot.ClaimTemplateName,
		&snapshot.PodClaimAlias, &snapshot.ConsumerContainer, &devices, &snapshot.Source,
		&snapshot.AdapterVersion, &snapshot.ObservedAt, &snapshot.Digest,
	)
	if err != nil {
		return KueuePreDeleteDRASnapshot{}, err
	}
	if createGeneration <= 0 || deleteGeneration <= 0 ||
		json.Unmarshal(devices, &snapshot.Devices) != nil {
		return KueuePreDeleteDRASnapshot{}, ErrInvalidPreDeleteDRASnapshot
	}
	snapshot.CreateGeneration = uint64(createGeneration)
	snapshot.DeleteGeneration = uint64(deleteGeneration)
	snapshot.ObservedAt = snapshot.ObservedAt.UTC().Truncate(time.Microsecond)
	snapshot.Job.Namespace = snapshot.Namespace
	snapshot.KueueWorkload.Namespace = snapshot.Namespace
	snapshot.Pod.Namespace = snapshot.Namespace
	snapshot.Claim.Namespace = snapshot.Namespace
	canonicalDevices, ok := canonicalDRADeviceSet(snapshot.Devices, func() string {
		if len(snapshot.Devices) == 0 {
			return ""
		}
		return snapshot.Devices[0].Request
	}())
	if !ok || !reflect.DeepEqual(canonicalDevices, snapshot.Devices) ||
		snapshot.Digest != kueuePreDeleteSnapshotDigest(snapshot) {
		return KueuePreDeleteDRASnapshot{}, ErrInvalidPreDeleteDRASnapshot
	}
	return snapshot, nil
}

func scanKueueDeleteTombstone(row rowScanner) (KueueDeleteTombstone, error) {
	var tomb KueueDeleteTombstone
	var generation int64
	var kind string
	err := row.Scan(
		&tomb.Namespace, &tomb.Request.TenantID, &tomb.Request.OperationID,
		&tomb.Name, &tomb.UID,
		&tomb.Request.WorkloadID, &tomb.Request.ProviderID, &tomb.Request.IdempotencyKey,
		&tomb.Request.RequestDigest, &generation, &kind,
		&tomb.Request.TargetResourceID, &tomb.Request.TargetResourceUID,
		&tomb.Acknowledged,
	)
	if err != nil {
		return KueueDeleteTombstone{}, err
	}
	if generation < 0 {
		return KueueDeleteTombstone{}, errors.New("kueue delete tombstone desired generation is corrupt")
	}
	tomb.Request.DesiredGeneration = uint64(generation)
	tomb.Request.Kind = operation.Kind(kind)
	return tomb, nil
}

func sameStoredCreatePin(namespace, name, uid string, req Request, got KueueCreatePin) bool {
	return got.Namespace == namespace && got.Name == name && got.UID == uid && sameRequest(got.Request, req)
}

func sameStoredDeleteTombstone(namespace, name, uid string, req Request, got KueueDeleteTombstone) bool {
	return got.Namespace == namespace && got.Name == name && got.UID == uid && sameRequest(got.Request, req)
}

func kueueBindingGeneration(v uint64) (int64, error) {
	if v > uint64(math.MaxInt64) {
		return 0, fmt.Errorf("kueue binding desired generation %d exceeds bigint", v)
	}
	return int64(v), nil
}

func postgresUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

var _ KueueJobBindingStore = (*PostgresKueueJobBindingStore)(nil)

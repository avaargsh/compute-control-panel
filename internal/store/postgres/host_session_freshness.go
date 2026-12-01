package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// hostHeartbeatObservation contains no session identifier, subject, digest or
// credential. This point-in-time projection is not allocation authority.
type hostHeartbeatObservation = hostidentity.HeartbeatObservation

// readHostHeartbeatFreshness is an unmounted internal query foundation.
// It requires independently authorized tenant/binding inputs and a trusted
// database reader. Existing session-writer privileges deliberately cannot
// execute this query. Do not mount it using an administrator connection.
// The statement's MVCC snapshot is not a transaction fence for later effects.
func (r *Repository) readHostHeartbeatFreshness(ctx context.Context, tenant string, expected hostidentity.Binding, maxAge time.Duration) (hostHeartbeatObservation, error) {
	var zero hostHeartbeatObservation
	if ctx == nil || r == nil || r.db == nil || !validHostSessionIdentity(tenant, 256) ||
		!validHostSessionBinding(expected) || maxAge <= 0 {
		return zero, ErrHostSessionInvalid
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelReadCommitted})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()

	var current hostidentity.SessionFence
	var observedAt, grantStart, grantRegistered time.Time
	var grantEnd, issuedAt, expiresAt, recordedAt sql.NullTime
	err = tx.QueryRowContext(ctx, `
		WITH db_clock AS MATERIALIZED (
			SELECT pg_catalog.statement_timestamp() AS observed_at
		)
		SELECT c.observed_at, g.not_before, g.registered_at, g.expires_at,
		       COALESCE(s.epoch, 0), COALESCE(s.session_id, ''),
		       COALESCE(s.host_id, ''), COALESCE(s.provider_id, ''),
		       COALESCE(s.cluster_scope, ''), COALESCE(s.node_uid, ''),
		       COALESCE(s.subject, ''), s.issued_at, s.expires_at,
		       COALESCE(h.sequence, 0), COALESCE(h.digest, ''), h.recorded_at
		FROM public.compute_host_identity_subject_grants AS g
		JOIN public.compute_host_identity_bindings AS b
		  ON b.host_id=g.host_id AND b.provider_id=g.provider_id
		 AND b.cluster_scope=g.cluster_scope AND b.node_uid=g.node_uid
		 AND b.subject=g.subject
		JOIN public.compute_providers AS p
		  ON p.provider_id=b.provider_id AND p.cluster_scope=b.cluster_scope
		CROSS JOIN db_clock AS c
		LEFT JOIN LATERAL (
			SELECT s0.* FROM public.compute_host_sessions AS s0
			WHERE s0.host_id=b.host_id ORDER BY s0.epoch DESC LIMIT 1
		) AS s ON true
		LEFT JOIN LATERAL (
			SELECT h0.sequence, h0.digest, h0.recorded_at
			FROM public.compute_host_session_heartbeats AS h0
			WHERE h0.host_id=s.host_id AND h0.epoch=s.epoch
			ORDER BY h0.sequence DESC LIMIT 1
		) AS h ON true
		WHERE g.tenant_id=$1 AND g.subject=$2 AND g.host_id=$3
		  AND g.provider_id=$4 AND g.cluster_scope=$5 AND g.node_uid=$6
		  AND g.service_name='compute-host-agent' AND g.revoked_at IS NULL
		  AND p.state='REGISTERED' AND pg_catalog.isfinite(g.not_before)
		  AND pg_catalog.isfinite(g.registered_at)
		  AND g.not_before<=c.observed_at AND g.registered_at<=c.observed_at
		  AND (g.expires_at IS NULL OR
		       (pg_catalog.isfinite(g.expires_at) AND g.expires_at>c.observed_at))
	`, tenant, expected.Subject, expected.HostID, expected.ProviderID, expected.ClusterScope, expected.NodeUID).Scan(
		&observedAt, &grantStart, &grantRegistered, &grantEnd,
		&current.Epoch, &current.SessionID, &current.Binding.HostID,
		&current.Binding.ProviderID, &current.Binding.ClusterScope,
		&current.Binding.NodeUID, &current.Binding.Subject, &issuedAt, &expiresAt,
		&current.LastSequence, &current.LastDigest, &recordedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return zero, ErrHostSessionUnauthorized
	}
	if err != nil {
		return zero, fmt.Errorf("read host heartbeat snapshot: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	if observedAt.IsZero() || grantStart.IsZero() || grantRegistered.IsZero() {
		return zero, ErrHostSessionRejected
	}
	result := hostHeartbeatObservation{
		Scope: hostidentity.ObservationScope{
			TenantID: tenant, HostID: expected.HostID, ProviderID: expected.ProviderID,
			ClusterScope: expected.ClusterScope, NodeUID: expected.NodeUID,
		},
		Epoch: current.Epoch, ObservedAt: observedAt.UTC(),
	}
	if current.Epoch == 0 {
		result.Freshness = hostidentity.HeartbeatFreshness{State: hostidentity.HeartbeatUnknown, ReasonCode: "HOST_SESSION_MISSING"}
		return result, nil
	}
	if !issuedAt.Valid || !expiresAt.Valid || issuedAt.Time.Before(grantStart) ||
		issuedAt.Time.Before(grantRegistered) || (grantEnd.Valid && expiresAt.Time.After(grantEnd.Time)) {
		return zero, ErrHostSessionRejected
	}
	current.IssuedAt, current.ExpiresAt = issuedAt.Time.UTC(), expiresAt.Time.UTC()
	if recordedAt.Valid {
		current.LastRecordedAt = recordedAt.Time.UTC()
	}
	result.Freshness = hostidentity.AssessHeartbeatFreshness(expected, current, observedAt, maxAge)
	if result.Freshness.State != hostidentity.HeartbeatUnknown {
		result.Sequence = current.LastSequence
		result.LastRecordedAt = current.LastRecordedAt
	}
	return result, nil
}

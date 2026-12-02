package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

type hostObserverQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// readRestrictedHostHeartbeat invokes only the candidate observer entrypoint.
// The trusted service must independently authorize tenant/binding and provision
// an execute-only connection. No raw-table or administrator fallback exists.
// This remains unmounted until the candidate becomes a numbered migration.
func readRestrictedHostHeartbeat(ctx context.Context, query hostObserverQuery, tenant string, binding hostidentity.Binding, maxAge time.Duration) (hostHeartbeatObservation, error) {
	var zero hostHeartbeatObservation
	if ctx == nil || query == nil || !validHostSessionIdentity(tenant, 256) ||
		!validHostSessionBinding(binding) || maxAge <= 0 {
		return zero, ErrHostSessionInvalid
	}
	var epoch, sequence int64
	var observed time.Time
	var issued, expires, recorded sql.NullTime
	err := query.QueryRowContext(ctx, `
		SELECT epoch, sequence, observed_at, issued_at, session_expires_at, recorded_at
		FROM public.compute_host_observer_snapshot($1,$2,$3,$4,$5,$6)
	`, tenant, binding.Subject, binding.HostID, binding.ProviderID, binding.ClusterScope, binding.NodeUID).Scan(
		&epoch, &sequence, &observed, &issued, &expires, &recorded,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return zero, ErrHostSessionUnauthorized
	}
	if err != nil {
		return zero, fmt.Errorf("read restricted host observation: %w", err)
	}
	if observed.IsZero() || epoch < 0 || sequence < 0 {
		return zero, ErrHostSessionRejected
	}
	result := hostHeartbeatObservation{
		Scope: hostidentity.ObservationScope{
			TenantID: tenant, HostID: binding.HostID, ProviderID: binding.ProviderID,
			ClusterScope: binding.ClusterScope, NodeUID: binding.NodeUID,
		},
		Epoch: epoch, ObservedAt: observed.UTC(),
	}
	if epoch == 0 {
		if sequence != 0 || issued.Valid || expires.Valid || recorded.Valid {
			return zero, ErrHostSessionRejected
		}
		result.Freshness = hostidentity.HeartbeatFreshness{State: hostidentity.HeartbeatUnknown, ReasonCode: "HOST_SESSION_MISSING"}
		return result, nil
	}
	if !issued.Valid || !expires.Valid || (sequence > 0) != recorded.Valid {
		return zero, ErrHostSessionRejected
	}
	var receiptTime time.Time
	if recorded.Valid {
		receiptTime = recorded.Time.UTC()
	}
	result.Freshness = hostidentity.AssessReceiptFreshness(epoch, sequence, issued.Time.UTC(), expires.Time.UTC(), receiptTime, observed.UTC(), maxAge)
	if result.Freshness.ReasonCode == "HOST_SESSION_INVALID" {
		return zero, ErrHostSessionRejected
	}
	if result.Freshness.State != hostidentity.HeartbeatUnknown {
		result.Sequence = sequence
		result.LastRecordedAt = receiptTime
	}
	return result, nil
}

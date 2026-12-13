package consoleauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/httpapi"
)

const consoleHostInventoryPath = "/api/v1/console/host-inventory"

// newHostInventoryConsoleReadHandler is an unmounted browser authorization
// adapter. The caller must supply a separately provisioned browser grant
// reader and bind read to the dedicated server mTLS transport for precisely
// this entire deployment scope (including the physical cluster UID).
// The existing SPIFFE-only PoolGrantReader is NOT a browser authorizer.
// In particular, never substitute the service principal for the user.
// Publication is an advisory snapshot, not an atomic revocation transaction.
func newHostInventoryConsoleReadHandler(m *Manager, binding pd.InventoryPoolBinding, clusterScope string,
	authorize func(context.Context, httpapi.WorkloadPrincipal, pd.InventoryPoolBinding) (pd.PoolGrantSnapshot, error),
	read func(context.Context, string) (json.RawMessage, error),
) (http.Handler, error) {
	if m == nil || m.cfg.Now == nil || m.originHost == "" || !binding.Valid() ||
		binding.Scope.Tenant != m.cfg.TenantID || binding.Scope.Project != m.cfg.ProjectID ||
		!hostEvidenceIdentity(clusterScope, 256) || authorize == nil || read == nil {
		return nil, errors.New("host inventory console requires independent authorization and fixed source")
	}
	expectedBinding, err := pd.HostInventoryBindingDigest(binding, clusterScope)
	if err != nil {
		return nil, errors.New("host inventory console requires valid source binding")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		deny := func(code int) { http.Error(w, "host inventory unavailable", code) }
		if r.URL.Path != consoleHostInventoryPath {
			deny(http.StatusNotFound)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			deny(http.StatusMethodNotAllowed)
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			deny(http.StatusBadRequest)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && origin != m.cfg.Origin {
			deny(http.StatusForbidden)
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site == "cross-site" || site == "same-site" {
			deny(http.StatusForbidden)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		r = r.WithContext(ctx)
		id, session, err := m.authSession(r)
		if err != nil {
			deny(http.StatusUnauthorized)
			return
		}
		authorizeCurrent := func() (pd.PoolGrantSnapshot, int) {
			principal, err := m.Authenticate(ctx, r)
			if err != nil {
				return pd.PoolGrantSnapshot{}, http.StatusUnauthorized
			}
			if ctx.Err() != nil {
				return pd.PoolGrantSnapshot{}, http.StatusBadGateway
			}
			grant, err := authorize(ctx, principal, binding)
			// The authorization reader can block. Recheck cancellation and the
			// original browser session before dispatching any service read.
			if ctx.Err() != nil {
				return pd.PoolGrantSnapshot{}, http.StatusBadGateway
			}
			if _, _, sessionErr := m.authSession(r); sessionErr != nil {
				return pd.PoolGrantSnapshot{}, http.StatusUnauthorized
			}
			now := m.cfg.Now()
			if err != nil || !grant.ValidFor(binding) || grant.Subject != principal.Subject ||
				grant.Service != principal.Service || grant.ClusterScope != clusterScope ||
				now.Before(grant.ObservedAt) || !now.Before(grant.ExpiresAt) {
				return pd.PoolGrantSnapshot{}, http.StatusForbidden
			}
			return grant, 0
		}
		before, status := authorizeCurrent()
		if status != 0 {
			deny(status)
			return
		}
		// Do not pass the browser request, its headers or principal to the
		// service transport. Its own independent identity is provisioned.
		raw, readErr := read(ctx, expectedBinding)
		after, status := authorizeCurrent()
		if status != 0 {
			deny(status)
			return
		}
		if !before.SameGrant(after) {
			deny(http.StatusForbidden)
			return
		}
		now := m.cfg.Now()
		if readErr != nil || ctx.Err() != nil || now.Before(after.ObservedAt) ||
			!now.Before(before.ObservedAt.Add(30*time.Second)) {
			deny(http.StatusBadGateway)
			return
		}
		body, err := validateHostInventoryEvidence(raw, binding.ProviderID, clusterScope, now)
		if err != nil {
			deny(http.StatusBadGateway)
			return
		}
		// Clip the validated projection to the original user grant and
		// session. An empty response is subject to the same authorization.
		var envelope map[string]json.RawMessage
		if json.Unmarshal(body, &envelope) != nil {
			deny(http.StatusBadGateway)
			return
		}
		deadline, ok := hostEvidenceTime(envelope["expires_at"])
		if !ok {
			deny(http.StatusBadGateway)
			return
		}
		for _, limit := range []time.Time{before.ExpiresAt, session.expires} {
			if limit.Before(deadline) {
				deadline = limit
			}
		}
		envelope["expires_at"], err = json.Marshal(deadline.UTC().Format(time.RFC3339Nano))
		if err != nil {
			deny(http.StatusBadGateway)
			return
		}
		body, err = json.Marshal(envelope)
		if err != nil {
			deny(http.StatusBadGateway)
			return
		}
		// Final session fence, after the potentially expensive data checks.
		// Never hold the manager mutex across an upstream read or socket write.
		m.mu.Lock()
		finalNow, clockOK := m.sessionClockLocked()
		current, exists := m.sessions[id]
		m.mu.Unlock()
		if !clockOK || !exists || !current.expires.Equal(session.expires) || !finalNow.Before(current.expires) {
			deny(http.StatusUnauthorized)
			return
		}
		if ctx.Err() != nil || finalNow.Before(now) || !finalNow.Before(deadline) ||
			!finalNow.Before(before.ObservedAt.Add(30*time.Second)) {
			deny(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}), nil
}

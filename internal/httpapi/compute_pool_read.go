package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
)

const computePoolReadPath = "/api/v1/compute-pool"

// ComputePoolReadAuthorizer grants the exact pool binding independently of
// generic observation access. The authority resolver must additionally
// verify the current Provider, pool grant, source policies and host coverage.
type ComputePoolReadAuthorizer interface {
	Read(context.Context, WorkloadPrincipal, pd.InventoryPoolBinding) (pd.PoolGrantSnapshot, error)
}

type ComputePoolReadDependencies struct {
	Authenticator WorkloadAuthenticator
	Authorizer    ComputePoolReadAuthorizer
	Binding       pd.InventoryPoolBinding
	Resolve       func(context.Context, pd.PoolGrantSnapshot) (pd.InventoryPoolHostAuthority, error)
	ReadEvidence  func(context.Context, pd.InventoryRevisionFence) (pd.InventoryPoolEvidence, error)
	Now           func() time.Time
	MaxWindow     time.Duration
}

type computePoolView struct {
	Kind                        string    `json:"kind"`
	DeclaredDevices             int       `json:"declared_devices"`
	DeclaredFreeOnCoveredHosts  int       `json:"declared_free_on_covered_hosts"`
	DeclaredFreeWithoutCoverage int       `json:"declared_free_without_coverage"`
	DeclaredNonFree             int       `json:"declared_non_free"`
	ExpiresAt                   time.Time `json:"expires_at"`
	PhysicalCapacityVerified    bool      `json:"physical_capacity_verified"`
}

// NewComputePoolReadHandler is intentionally unmounted. The trusted
// deployment must supply independent pool-specific authorization, current
// authority/evidence readers and a clock consistent with the authority clock.
// The resolver supplies bracketed Host Liveness receipts, not raw coverage.
// No caller-controlled scope, signer policy, or raw evidence is accepted.
func NewComputePoolReadHandler(d ComputePoolReadDependencies) (http.Handler, error) {
	if missingProviderManagementDependency(d.Authenticator) || missingProviderManagementDependency(d.Authorizer) ||
		!d.Binding.Valid() || d.Resolve == nil || d.ReadEvidence == nil || d.Now == nil ||
		d.MaxWindow <= 0 || d.MaxWindow > 30*time.Second {
		return nil, errors.New("compute pool read requires fixed scope, authorization, sources and clock")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.URL.Path != computePoolReadPath {
			writeWorkloadAPIError(w, 404, "NOT_FOUND", "The endpoint was not found")
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeWorkloadAPIError(w, 405, "METHOD_NOT_ALLOWED", "Only GET is supported")
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			writeWorkloadAPIError(w, 400, "INVALID_QUERY", "Query parameters are not supported")
			return
		}
		authorize := func() (pd.PoolGrantSnapshot, bool) {
			p, err := d.Authenticator.Authenticate(r.Context(), r)
			if err != nil || !validWorkloadPrincipal(p) {
				writeWorkloadAPIError(w, 401, "UNAUTHENTICATED", "A valid service identity is required")
				return pd.PoolGrantSnapshot{}, false
			}
			if p.TenantID != d.Binding.Scope.Tenant || !projectAllowed(p, d.Binding.Scope.Project) {
				writeWorkloadAPIError(w, 403, "COMPUTE_POOL_READ_DENIED", "Compute pool access is denied")
				return pd.PoolGrantSnapshot{}, false
			}
			grant, err := d.Authorizer.Read(r.Context(), p, d.Binding)
			if err != nil || !grant.ValidFor(d.Binding) || grant.Subject != p.Subject || grant.Service != p.Service {
				writeWorkloadAPIError(w, 403, "COMPUTE_POOL_READ_DENIED", "Compute pool access is denied")
				return pd.PoolGrantSnapshot{}, false
			}
			return grant, true
		}
		before, ok := authorize()
		if !ok {
			return
		}
		lastObserved := before.ObservedAt
		view, err := pd.ReadInventoryPoolViewWithHosts(r.Context(), d.Binding, func(ctx context.Context, binding pd.InventoryPoolBinding) (pd.InventoryPoolHostAuthority, error) {
			snapshot, err := d.Resolve(ctx, before)
			a := snapshot.Authority
			if err != nil || binding != d.Binding || a.Fence != before.Fence ||
				a.ProviderVersion != before.ProviderVersion || a.ObservedAt.Before(lastObserved) ||
				!a.ObservedAt.Before(before.ExpiresAt) {
				return pd.InventoryPoolHostAuthority{}, pd.ErrUnproven
			}
			for _, host := range snapshot.Hosts {
				if host.Route.Host.ClusterScope != before.ClusterScope {
					return pd.InventoryPoolHostAuthority{}, pd.ErrUnproven
				}
			}
			lastObserved = a.ObservedAt
			return snapshot, nil
		}, d.ReadEvidence, d.MaxWindow)
		after, ok := authorize()
		if !ok {
			return
		}
		if !before.SameGrant(after) || after.ObservedAt.Before(lastObserved) {
			writeWorkloadAPIError(w, 403, "COMPUTE_POOL_READ_DENIED", "Compute pool access is denied")
			return
		}
		// The returned advisory view may never outlive the authorization used
		// for its evidence reads, even if every signer/host receipt lasts longer.
		if before.ExpiresAt.Before(view.Coverage.ExpiresAt) {
			view.Coverage.ExpiresAt = before.ExpiresAt
		}
		now := d.Now()
		body, valid := projectComputePoolResponse(view, now)
		if err != nil || r.Context().Err() != nil || now.Before(after.ObservedAt) || !valid {
			writeWorkloadAPIError(w, 502, "COMPUTE_POOL_SOURCE_FAILED", "The compute pool source cannot be verified")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}), nil
}

func projectComputePoolResponse(v pd.InventoryPoolView, now time.Time) (computePoolView, bool) {
	c := v.Coverage
	if now.IsZero() || !now.Before(c.ExpiresAt) || c.PhysicalCapacityVerified ||
		v.DeclaredDevices <= 0 || v.DeclaredDevices > 65536 ||
		c.DeclaredFreeOnCoveredHosts < 0 || c.DeclaredFreeOnCoveredHosts > v.DeclaredDevices ||
		c.DeclaredFreeWithoutCoverage < 0 || c.DeclaredFreeWithoutCoverage > v.DeclaredDevices ||
		c.DeclaredNonFree < 0 || c.DeclaredNonFree > v.DeclaredDevices ||
		c.DeclaredFreeOnCoveredHosts+c.DeclaredFreeWithoutCoverage+c.DeclaredNonFree != v.DeclaredDevices {
		return computePoolView{}, false
	}
	return computePoolView{
		Kind: "SIGNED_INVENTORY_DECLARATION_COVERAGE", DeclaredDevices: v.DeclaredDevices,
		DeclaredFreeOnCoveredHosts: c.DeclaredFreeOnCoveredHosts, DeclaredFreeWithoutCoverage: c.DeclaredFreeWithoutCoverage,
		DeclaredNonFree: c.DeclaredNonFree, ExpiresAt: c.ExpiresAt.UTC(),
	}, true
}

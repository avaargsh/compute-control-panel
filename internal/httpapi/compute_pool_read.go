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
	AuthorizeComputePoolRead(context.Context, WorkloadPrincipal, pd.InventoryPoolBinding) error
}

type ComputePoolReadDependencies struct {
	Authenticator WorkloadAuthenticator
	Authorizer    ComputePoolReadAuthorizer
	Binding       pd.InventoryPoolBinding
	Resolve       func(context.Context, pd.InventoryPoolBinding) (pd.InventoryPoolHostAuthority, error)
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
		authorize := func() (WorkloadPrincipal, bool) {
			p, err := d.Authenticator.Authenticate(r.Context(), r)
			if err != nil || !validWorkloadPrincipal(p) {
				writeWorkloadAPIError(w, 401, "UNAUTHENTICATED", "A valid service identity is required")
				return WorkloadPrincipal{}, false
			}
			if p.TenantID != d.Binding.Scope.Tenant || !projectAllowed(p, d.Binding.Scope.Project) ||
				d.Authorizer.AuthorizeComputePoolRead(r.Context(), p, d.Binding) != nil {
				writeWorkloadAPIError(w, 403, "COMPUTE_POOL_READ_DENIED", "Compute pool access is denied")
				return WorkloadPrincipal{}, false
			}
			return p, true
		}
		before, ok := authorize()
		if !ok {
			return
		}
		view, err := pd.ReadInventoryPoolViewWithHosts(r.Context(), d.Binding, d.Resolve, d.ReadEvidence, d.MaxWindow)
		after, ok := authorize()
		if !ok {
			return
		}
		if before.Subject != after.Subject || before.Service != after.Service {
			writeWorkloadAPIError(w, 403, "COMPUTE_POOL_READ_DENIED", "Compute pool access is denied")
			return
		}
		body, valid := projectComputePoolResponse(view, d.Now())
		if err != nil || r.Context().Err() != nil || !valid {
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

package observation

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"math"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// CheckHistoricalThermalPlacement checks the integrity of persisted signed
// demand bytes, their exact scope/revisions, and all host-to-constraint
// contributions against the persisted aggregate charges. It does NOT
// re-establish signer trust, verify current topology, prove GPU assignment,
// or authorize a refund. Rack/routes came from the provisioned topology at
// reservation time; the v1 demand signature covers host identities/watts
// and the topology revision, not the topology content itself.
func CheckHistoricalThermalPlacement(scope ThermalAllocationScope, facility, topology, budgetDigest, demandDigest string,
	payload, signature []byte, hosts []ThermalHostCharge, aggregate []ThermalConstraintAssessment) error {
	const prefix = "ccp/thermal-demand/v1\x00"
	deny := ErrThermalBudgetUnproven
	if !scope.Valid() || !redfishID.MatchString(facility) || !redfishID.MatchString(topology) ||
		!thermalDigest.MatchString(budgetDigest) || thermalPayloadDigest(payload) != demandDigest ||
		len(signature) != ed25519.SignatureSize || !bytes.HasPrefix(payload, []byte(prefix)) {
		return deny
	}
	var claim ThermalDemandClaim
	if json.Unmarshal(payload[len(prefix):], &claim) != nil || claim.Allocation.Scope != scope ||
		!claim.Allocation.Valid() || claim.BudgetSHA256 != budgetDigest || claim.Demand.FacilityID != facility ||
		claim.Demand.TopologyRevision != topology || len(claim.Demand.Hosts) == 0 {
		return deny
	}
	canonical, err := ThermalDemandSigningBytes(claim)
	if err != nil || !bytes.Equal(canonical, payload) {
		return deny
	}
	expected := make(map[hostidentity.ObservationScope]int64, len(claim.Demand.Hosts))
	hostKeys := make(map[facilityHostKey]bool, len(claim.Demand.Hosts))
	nodes := make(map[[4]string]bool, len(claim.Demand.Hosts))
	for _, h := range claim.Demand.Hosts {
		key := facilityKey(h.Host)
		node := [4]string{h.Host.TenantID, h.Host.ProviderID, h.Host.ClusterScope, h.Host.NodeUID}
		if !h.Host.Valid() || h.Host.TenantID != scope.TenantID || h.Host.ProviderID != scope.ProviderID ||
			!redfishID.MatchString(h.Host.HostID) || !redfishID.MatchString(h.Host.ClusterScope) || !redfishID.MatchString(h.Host.NodeUID) ||
			h.UpperWatts <= 0 || hostKeys[key] || nodes[node] {
			return deny
		}
		expected[h.Host] = h.UpperWatts
		hostKeys[key], nodes[node] = true, true
	}
	type hostState struct {
		rack         string
		scopes       map[ThermalConstraintScope]bool
		cooling, cdu bool
	}
	seen := make(map[hostidentity.ObservationScope]*hostState, len(expected))
	totals := make(map[ThermalConstraintScope]int64)
	for _, h := range hosts {
		if expected[h.Host] <= 0 || expected[h.Host] != h.Watts || !redfishID.MatchString(h.RackID) ||
			!validHistoricalThermalScope(h.Scope) {
			return deny
		}
		state := seen[h.Host]
		if state == nil {
			state = &hostState{rack: h.RackID, scopes: make(map[ThermalConstraintScope]bool)}
			seen[h.Host] = state
		}
		if state.rack != h.RackID || state.scopes[h.Scope] || totals[h.Scope] > math.MaxInt64-h.Watts {
			return deny
		}
		state.scopes[h.Scope] = true
		state.cooling = state.cooling || h.Scope.Kind == ThermalConstraintDomain
		state.cdu = state.cdu || h.Scope.Kind == ThermalConstraintCDU
		totals[h.Scope] += h.Watts
	}
	if len(seen) != len(expected) || len(aggregate) != len(totals) {
		return deny
	}
	for _, state := range seen {
		if !state.scopes[ThermalConstraintScope{Kind: ThermalConstraintFacility}] || !state.cooling || !state.cdu {
			return deny
		}
	}
	for _, a := range aggregate {
		if a.DemandWatts <= 0 || totals[a.Scope] != a.DemandWatts {
			return deny
		}
		delete(totals, a.Scope)
	}
	if len(totals) != 0 {
		return deny
	}
	return nil
}

func validHistoricalThermalScope(s ThermalConstraintScope) bool {
	switch s.Kind {
	case ThermalConstraintFacility:
		return s.DomainID == "" && s.SourceID == "" && s.CDUID == ""
	case ThermalConstraintDomain:
		return redfishID.MatchString(s.DomainID) && s.SourceID == "" && s.CDUID == ""
	case ThermalConstraintCDU:
		return s.DomainID == "" && redfishID.MatchString(s.SourceID) && redfishID.MatchString(s.CDUID)
	default:
		return false
	}
}

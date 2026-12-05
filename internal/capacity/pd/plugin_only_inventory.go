package pd

import (
	"slices"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

// PluginOnlyDevice declares a whole-device identity in an exclusively
// device-plugin inventory. Neither the opaque ID nor the resource class is
// interpreted as a GPU UUID. Partitioned/shared devices are unsupported.
type PluginOnlyDevice struct {
	PhysicalUID, NodeUID, ResourceName, PluginDeviceID string
	State                                              string
	WholeDevice                                        bool
}

// PluginOnlyInventoryClaim is a distinct signing domain, not an alias of DRA
// inventory. Complete means the signer declares coverage of this configured
// plugin-only scope; no comparison with a mixed/DRA pool is implied.
type PluginOnlyInventoryClaim struct {
	Source   SourceMeta
	Complete bool
	Devices  []PluginOnlyDevice
}

type VerifiedPluginOnlyInventory struct {
	source     SourceMeta
	devices    []PluginOnlyDevice
	digest     string
	validUntil time.Time
}

func (v VerifiedPluginOnlyInventory) ContentDigest() string       { return v.digest }
func (v VerifiedPluginOnlyInventory) ValidUntil() time.Time       { return v.validUntil }
func (v VerifiedPluginOnlyInventory) Devices() []PluginOnlyDevice { return slices.Clone(v.devices) }

// ValidFor checks a verified receipt against the independently current fence.
// It does not resolve or authorize that fence.
func (v VerifiedPluginOnlyInventory) ValidFor(now time.Time, fence InventoryRevisionFence) bool {
	s := v.source
	return v.digest != "" && len(v.devices) > 0 && !now.IsZero() &&
		!now.Before(time.UnixMilli(s.ObservedAtMillis)) && now.Before(v.validUntil) &&
		s.Scope == fence.Scope && s.ProviderID == fence.ProviderID && s.ClusterUID == fence.ClusterUID &&
		s.PoolRevision == fence.PoolRevision && s.TopologyRevision == fence.TopologyRevision
}

func PluginOnlyInventorySigningBytes(v PluginOnlyInventoryClaim) ([]byte, error) {
	return signedPayload("ccp/gpu-plugin-only-inventory/v1\x00", v)
}

// VerifyPluginOnlyInventory requires independently configured authority for
// an exclusively plugin-only scope. It does not register a signer, discover
// hardware, authenticate the underlying identity measurements, or confer
// capacity, health, scheduling or release authority.
func VerifyPluginOnlyInventory(now time.Time, claim PluginOnlyInventoryClaim, signature []byte, policy SourcePolicy) (VerifiedPluginOnlyInventory, error) {
	fail := func() (VerifiedPluginOnlyInventory, error) { return VerifiedPluginOnlyInventory{}, ErrUnproven }
	if now.IsZero() || !claim.Complete || len(claim.Devices) == 0 || len(claim.Devices) > 65536 {
		return fail()
	}
	claim.Devices = slices.Clone(claim.Devices)
	payload, err := PluginOnlyInventorySigningBytes(claim)
	if err != nil || !validSource(now, claim.Source, policy, payload, signature) {
		return fail()
	}
	expires := earlier(policy.ValidUntil, time.UnixMilli(claim.Source.ObservedAtMillis).Add(policy.MaxAge))
	if !now.Before(expires) {
		return fail()
	}
	last := ""
	native := make(map[[2]string]bool, len(claim.Devices))
	for _, d := range claim.Devices {
		for _, id := range []string{d.PhysicalUID, d.NodeUID, d.ResourceName, d.PluginDeviceID} {
			if !validPluginIdentity(id) {
				return fail()
			}
		}
		// Reject ambiguity even if the same opaque ID is advertised in
		// different resource classes on the same Node.
		key := [2]string{d.NodeUID, d.PluginDeviceID}
		if !d.WholeDevice || d.PhysicalUID <= last || native[key] {
			return fail()
		}
		switch d.State {
		case "FREE", "RESERVED", "ACTIVE", "DRAINING", "UNKNOWN", "UNHEALTHY":
			// State is signed declaration only; not a capacity input.
		default:
			return fail()
		}
		last, native[key] = d.PhysicalUID, true
	}
	return VerifiedPluginOnlyInventory{source: claim.Source, devices: claim.Devices, digest: hashBytes(payload), validUntil: expires}, nil
}

// PluginOnlyPodCandidates reports positive references for an exact currently
// correlated Pod. Distinct signed candidate identities are not physical usage.
// Other correlated Pods in the same namespace are represented only by owner
// conflicts; missing references
// do not establish FREE/release. Never merge this result with a DRA result.
type PluginOnlyPodCandidates struct {
	InventoryDigest, NodeUID, Namespace, PodUID, PodResourceVersion string
	Devices                                                         []PluginOnlyCandidate
	UnmappedPluginReferences                                        int
	ValidUntil                                                      time.Time
}

type PluginOnlyCandidate struct {
	PhysicalUID, DeclaredState               string
	PluginReferences                         int
	OwnerConflict, ConflictsWithDeclaredFree bool
}

// ProjectPluginOnlyPodCandidates is an advisory projection using a trusted
// current fence, authorized Node/namespace route and exact independent Pod
// identity (e.g. a pinned roster). The actual collection is external. Any
// target DRA claim reference is unsupported. Unknown native IDs stay unmapped.
func ProjectPluginOnlyPodCandidates(now time.Time, inventory VerifiedPluginOnlyInventory, fence InventoryRevisionFence, nodeUID, namespace string, target gpuobservation.PodIdentity, observed gpuobservation.CorrelatedObservation, maxAge time.Duration) (PluginOnlyPodCandidates, error) {
	fail := func() (PluginOnlyPodCandidates, error) { return PluginOnlyPodCandidates{}, ErrUnproven }
	s := inventory.source
	if !inventory.ValidFor(now, fence) || target.Namespace != namespace || target.Deleting || !validPluginIdentity(observed.NodeResourceVersion) {
		return fail()
	}
	byAlias := map[[2]string]pluginDeviceIdentity{}
	for _, d := range inventory.devices {
		if d.NodeUID == nodeUID {
			byAlias[[2]string{d.ResourceName, d.PluginDeviceID}] = pluginDeviceIdentity{physicalUID: d.PhysicalUID, state: d.State}
		}
	}
	at := time.UnixMilli(s.ObservedAtMillis)
	comparison, err := projectPluginReferences(now, at, inventory.validUntil, nodeUID, namespace, observed, maxAge, byAlias)
	if err != nil {
		return fail()
	}
	found := false
	for _, p := range observed.Pods {
		if p.UID == target.UID || p.Name == target.Name {
			if p != target {
				return fail()
			}
			found = true
		}
	}
	if !found {
		return fail() // no positive correlated identity; absence is not release
	}
	for _, a := range observed.Snapshot.ClaimReferences {
		if a.Pod == target.Name {
			return fail()
		}
	}
	total := 0
	for _, a := range observed.Snapshot.PluginAssignments {
		if a.Pod == target.Name {
			total++
		}
	}
	out := PluginOnlyPodCandidates{InventoryDigest: inventory.digest, NodeUID: nodeUID, Namespace: namespace, PodUID: target.UID, PodResourceVersion: target.ResourceVersion, ValidUntil: earlier(inventory.validUntil, observed.Snapshot.StartedAt.Add(maxAge))}
	mapped := 0
	for _, d := range comparison.Devices {
		refs, conflict := 0, false
		for _, owner := range d.Owners {
			if owner.PodUID == target.UID {
				refs++
			} else {
				conflict = true
			}
		}
		if refs == 0 {
			continue
		}
		mapped += refs
		out.Devices = append(out.Devices, PluginOnlyCandidate{PhysicalUID: d.PhysicalUID, DeclaredState: d.DeclaredState, PluginReferences: refs, OwnerConflict: conflict, ConflictsWithDeclaredFree: d.ConflictsWithDeclaredFree})
	}
	if total == 0 || mapped > total {
		return fail()
	}
	out.UnmappedPluginReferences = total - mapped
	return out, nil
}

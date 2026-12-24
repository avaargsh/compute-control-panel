package hostidentity

import "time"

// HostInventoryEvidence is a sanitized read-only display projection of a
// bracketed host liveness observation, not device identity or capacity evidence.
type HostInventoryEvidence struct {
	HostID               string    `json:"host_id"`
	ProviderID           string    `json:"provider_id"`
	ClusterScope         string    `json:"cluster_scope"`
	NodeUID              string    `json:"node_uid"`
	NodeResourceVersion  string    `json:"node_resource_version"`
	LeaseUID             string    `json:"lease_uid"`
	LeaseResourceVersion string    `json:"lease_resource_version"`
	LastRecordedAt       time.Time `json:"last_recorded_at"`
	ObservedAt           time.Time `json:"observed_at"`
	ExpiresAt            time.Time `json:"expires_at"`
}

// InventoryEvidence projects a currently valid receipt for the exact expected
// host binding. The caller must independently authorize the consumer project,
// resolve the physical cluster mapping and supply an authoritative clock.
// This does not authenticate a caller, recheck revocation or grant capacity.
// On failure no identity or evidence fields are returned.
func (r HostLivenessReceipt) InventoryEvidence(expected ObservationScope, now time.Time) (HostInventoryEvidence, bool) {
	observed, expires, ok := r.Window(expected, now)
	if !ok {
		return HostInventoryEvidence{}, false
	}
	return HostInventoryEvidence{
		HostID: r.scope.HostID, ProviderID: r.scope.ProviderID,
		ClusterScope: r.scope.ClusterScope, NodeUID: r.scope.NodeUID,
		NodeResourceVersion: r.nodeVersion, LeaseUID: r.leaseUID,
		LeaseResourceVersion: r.leaseVersion, LastRecordedAt: r.recordedAt,
		ObservedAt: observed, ExpiresAt: expires,
	}, true
}

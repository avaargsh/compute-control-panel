package pd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
)

const HostInventoryBindingHeader = "X-CCP-Host-Inventory-Binding"

// HostInventoryBindingDigest identifies the complete fixed source scope. It
// is a consistency check over authenticated transport, not a signature, a
// grant, a freshness proof or a substitute for independent authorization.
func HostInventoryBindingDigest(b InventoryPoolBinding, clusterScope string) (string, error) {
	if !b.Valid() || !validID(clusterScope) {
		return "", errors.New("invalid host inventory binding")
	}
	canonical, err := json.Marshal([]string{
		"ccp.host-inventory.binding/v1", b.Scope.Tenant, b.Scope.Project, b.Scope.Pool,
		b.ProviderID, b.ClusterUID, clusterScope, b.Scope.Model, b.Scope.GPU, b.Scope.Shape, b.Scope.Fabric,
	})
	if err != nil {
		return "", errors.New("invalid host inventory binding")
	}
	digest := sha256.Sum256(canonical)
	return hex.EncodeToString(digest[:]), nil
}

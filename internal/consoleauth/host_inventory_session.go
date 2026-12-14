package consoleauth

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
)

// Presentation metadata only; never accepted as a grant or credential.
type hostInventorySessionScope struct {
	TenantID     string `json:"tenant_id"`
	ProjectID    string `json:"project_id"`
	PoolID       string `json:"pool_id"`
	ProviderID   string `json:"provider_id"`
	ClusterScope string `json:"cluster_scope"`
	ClusterUID   string `json:"cluster_uid"`
	ModelID      string `json:"model_id"`
	GPUID        string `json:"gpu_id"`
	ShapeID      string `json:"shape_id"`
	FabricID     string `json:"fabric_id"`
	Marker       string `json:"marker"`
}

func newHostInventorySessionScope(b pd.InventoryPoolBinding, clusterScope string) *hostInventorySessionScope {
	return &hostInventorySessionScope{
		TenantID: b.Scope.Tenant, ProjectID: b.Scope.Project, PoolID: b.Scope.Pool,
		ProviderID: b.ProviderID, ClusterScope: clusterScope, ClusterUID: b.ClusterUID,
		ModelID: b.Scope.Model, GPUID: b.Scope.GPU, ShapeID: b.Scope.Shape, FabricID: b.Scope.Fabric,
	}
}

func (m *Manager) hostInventorySessionMetadata(session storedSession) *hostInventorySessionScope {
	if m.hostInventoryScope == nil || session.csrf == "" {
		return nil
	}
	scope := *m.hostInventoryScope
	digest := sha256.Sum256([]byte("ccp-host-inventory-presentation-v1\x00" + session.csrf))
	scope.Marker = hex.EncodeToString(digest[:])
	return &scope
}

package consoleauth

// hostInventorySessionScope is fixed deployment metadata, not a grant, a
// freshness proof or permission to read evidence. It must never contain
// credentials, grant IDs, file paths or service transport configuration.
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
}

type consoleSessionResponse struct {
	Authenticated      bool                       `json:"authenticated"`
	ProjectID          string                     `json:"project_id"`
	CSRFToken          string                     `json:"csrf_token"`
	HostInventoryScope *hostInventorySessionScope `json:"host_inventory_scope,omitempty"`
}

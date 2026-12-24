package workloadintent

import "github.com/avaargsh/compute-control-panel/internal/operation"

// WorkloadDeleteRequest is assembled by the server. Only Authorization
// may be supplied by the client; other fields come from durable state.
type WorkloadDeleteRequest struct {
	APIVersion        string                        `json:"api_version"`
	TenantID          string                        `json:"tenant_id"`
	ProjectID         string                        `json:"project_id"`
	OwnerRef          WorkloadOwnerRef              `json:"owner_ref"`
	WorkloadID        string                        `json:"workload_id"`
	DesiredGeneration uint64                        `json:"desired_generation"`
	Kind              operation.Kind                `json:"operation_kind"`
	Authorization     *WorkloadAuthorizationRequest `json:"authorization,omitempty"`
}

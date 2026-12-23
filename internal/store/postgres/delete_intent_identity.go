package postgres

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

// DeleteOperationIntentDigest preserves the existing v1 DELETE provider digest.
func DeleteOperationIntentDigest(requestDigest string, create operation.Operation) (string, error) {
	wire, err := json.Marshal(struct {
		RequestDigest     string         `json:"request_digest"`
		Generation        uint64         `json:"generation"`
		Kind              operation.Kind `json:"operation_kind"`
		CreateID          string         `json:"create_operation_id"`
		ProviderID        string         `json:"provider_id"`
		TargetResourceID  string         `json:"target_resource_id"`
		TargetResourceUID string         `json:"target_resource_uid"`
	}{requestDigest, create.Generation + 1, operation.Delete, create.ID, create.ProviderID,
		create.ProviderResourceID, create.ProviderResourceUID})
	if err != nil {
		return "", err
	}
	return DigestRequest(wire)
}

// DeleteRequestIntentDigest hashes the canonical server-derived request, without transient authorization.
func DeleteRequestIntentDigest(request workloadintent.WorkloadDeleteRequest) (string, error) {
	request.Authorization = nil
	normalized, err := json.Marshal(request)
	if err != nil {
		return "", err
	}
	return DigestRequest(normalized)
}

func scopedDeleteRequestDigest(scope WorkloadDeleteScope, o operation.Operation) (string, error) {
	return DeleteRequestIntentDigest(workloadintent.WorkloadDeleteRequest{
		APIVersion: workloadintent.APIVersion, TenantID: o.TenantID, ProjectID: scope.ProjectID,
		OwnerRef:   workloadintent.WorkloadOwnerRef{Service: scope.OwnerService, ResourceType: scope.OwnerResourceType, ResourceID: scope.OwnerResourceID},
		WorkloadID: o.WorkloadID, DesiredGeneration: o.Generation, Kind: o.Kind,
	})
}

// DeleteOperationIdempotencyKey binds the server-accepted request key to the DELETE domain.
func DeleteOperationIdempotencyKey(tenantID, requestKey string) string {
	sum := sha256.Sum256([]byte(tenantID + "\x00" + requestKey + "\x00DELETE"))
	return "workload-delete:" + hex.EncodeToString(sum[:])
}

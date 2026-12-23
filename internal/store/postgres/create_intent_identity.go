package postgres

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

// CreateOperationIntentDigest preserves the Workload v1 CREATE digest domain.
func CreateOperationIntentDigest(requestDigest string) (string, error) {
	intent, err := json.Marshal(struct {
		RequestDigest string `json:"request_digest"`
		Generation    uint64 `json:"generation"`
		Kind          string `json:"operation_kind"`
	}{
		RequestDigest: requestDigest,
		Generation:    1,
		Kind:          string(operation.Create),
	})
	if err != nil {
		return "", err
	}
	return DigestRequest(intent)
}

// CreateOperationIdempotencyKey preserves Workload v1 CREATE correlation.
func CreateOperationIdempotencyKey(tenantID, requestKey string) string {
	sum := sha256.Sum256([]byte(tenantID + "\x00" + requestKey + "\x00CREATE"))
	return "workload-create:" + hex.EncodeToString(sum[:])
}

// DecodeWorkloadCreate uses the shared v1 typed normalization and the original
// request digest function, including strict JSON token validation.
func DecodeWorkloadCreate(body []byte) (workloadintent.WorkloadCreateRequest, []byte, string, error) {
	request, normalized, err := workloadintent.NormalizeCreate(body)
	if err != nil {
		return workloadintent.WorkloadCreateRequest{}, nil, "", err
	}
	digest, err := DigestRequest(normalized)
	if err != nil {
		return workloadintent.WorkloadCreateRequest{}, nil, "", err
	}
	return request, normalized, digest, nil
}

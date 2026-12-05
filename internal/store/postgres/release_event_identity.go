package postgres

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// DRAReleaseCommitEventID is the stable identity shared by the existing DRA
// release producer and its facility accounting consumer. It is not evidence
// authentication or permission to release an Allocation.
func DRAReleaseCommitEventID(tenantID, allocationID, deleteOperationID string) (string, error) {
	identity, err := json.Marshal([3]string{tenantID, allocationID, deleteOperationID})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(append([]byte("CCP:DRA:ReleaseCommitEvent:v1\n"), identity...))
	return "sha256:" + hex.EncodeToString(digest[:]), nil
}

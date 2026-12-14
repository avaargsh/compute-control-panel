package provider

import (
	"context"
	"database/sql"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

// ReadPinnedPreDeleteDRASnapshotSameTx reads the existing immutable snapshot
// and CREATE pin in the caller's transaction. The caller must authorize the
// namespace and scope and independently fence the authoritative operations.
// This is structural history for one Claim, not whole-Allocation coverage,
// source attestation or release authority. No production role is provisioned.
func ReadPinnedPreDeleteDRASnapshotSameTx(ctx context.Context, tx *sql.Tx, namespace string, create, remove Request) (KueuePreDeleteDRASnapshot, error) {
	reject := func() (KueuePreDeleteDRASnapshot, error) {
		return KueuePreDeleteDRASnapshot{}, ErrPreDeleteDRASnapshotRequired
	}
	if ctx == nil || tx == nil || ctx.Err() != nil || !validKubeName(namespace) ||
		create.Validate() != nil || create.Kind != operation.Create ||
		remove.Validate() != nil || remove.Kind != operation.Delete {
		return reject()
	}
	snapshot, ok, err := queryKueuePreDeleteSnapshot(ctx, tx, selectKueuePreDeleteSnapshotSQL, namespace, remove.TenantID, remove.OperationID)
	if err != nil || !ok {
		return reject()
	}
	pin, ok, err := queryKueueCreatePin(ctx, tx, selectKueueCreatePinSQL, namespace, create.TenantID, create.OperationID)
	if err != nil || !ok || pin.Request != create {
		return reject()
	}
	canonical, err := validateKueuePreDeleteDRASnapshot(namespace, remove, pin, snapshot)
	if err != nil || canonical.Digest != snapshot.Digest {
		return reject()
	}
	return snapshot, nil
}

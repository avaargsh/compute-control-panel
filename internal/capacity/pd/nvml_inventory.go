package pd

import (
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

// NVMLInventoryComparison is advisory and binds differences to one inventory
// revision and Node. It does not establish physical capacity or source trust.
type NVMLInventoryComparison struct {
	InventoryDigest, NodeUID string
	UUIDs                    gpuobservation.NVMLUUIDComparison
}

// CompareNativeUUIDInventory is only for deployments that independently establish
// that PhysicalUID explicitly denotes the canonical NVIDIA UUID and that the
// raw snapshot was collected on the supplied trusted Node UID. Other inventory
// identity schemes require a separate authenticated mapping; never infer one
// from a plugin ID or DRA tuple. Recheck authority before each comparison.
func CompareNativeUUIDInventory(now time.Time, inventory VerifiedInventory, fence InventoryRevisionFence, nodeUID string, observed gpuobservation.NVMLSnapshot, maxAge time.Duration) (NVMLInventoryComparison, error) {
	if _, err := ProjectInventoryHostCoverage(now, inventory, fence, nil); err != nil || !validID(nodeUID) || observed.StartedAt.Before(time.UnixMilli(inventory.source.ObservedAtMillis)) {
		return NVMLInventoryComparison{}, ErrUnproven
	}
	var declared []string
	for _, g := range inventory.devices {
		if g.NodeUID == nodeUID {
			declared = append(declared, g.PhysicalUID)
		}
	}
	comparison, err := gpuobservation.CompareDeclaredNVMLUUIDs(now, declared, observed, maxAge)
	if err != nil {
		return NVMLInventoryComparison{}, ErrUnproven
	}
	return NVMLInventoryComparison{InventoryDigest: inventory.digest, NodeUID: nodeUID, UUIDs: comparison}, nil
}

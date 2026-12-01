package main

import (
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
	"github.com/avaargsh/compute-control-panel/internal/httpapi"
	"github.com/avaargsh/compute-control-panel/internal/kubeinventory"
)

// newReferenceReader reuses the pinned API origin, CA, tenant and project,
// but never the inventory credential. The deployment must bind the local
// socket to the intended Node and protect its parent directories. This
// preview supports only a root-owned kubelet peer, not rootless kubelets.
func newReferenceReader(inventory kubeinventory.Config, c referenceConfig) (httpapi.GPUReferenceReader, error) {
	inventory.TokenFile = c.TokenFile
	inventory.ResourceNames = []string{c.Resource}
	inventory.Timeout = 10 * time.Second
	return kubeinventory.NewNodeReferenceReader(inventory, kubeinventory.NodeReferenceBinding{
		NodeName: c.NodeName, NodeUID: c.NodeUID, Namespace: c.Namespace,
	}, gpuobservation.NewPodResourcesGRPCReader(c.Socket, 0))
}

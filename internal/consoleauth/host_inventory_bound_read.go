package consoleauth

import (
	"context"
	"errors"
	"net/http"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/httpapi"
)

// newBoundHostInventoryConsoleReadHandler is the unmounted composition
// boundary. The browser grant and the dedicated mTLS source must describe
// exactly the same deployment binding, even for empty evidence. Callers must
// independently provision user grants and trusted service configuration.
func newBoundHostInventoryConsoleReadHandler(m *Manager, binding pd.InventoryPoolBinding, clusterScope string,
	authorize func(context.Context, httpapi.WorkloadPrincipal, pd.InventoryPoolBinding) (pd.PoolGrantSnapshot, error),
	transport *hostInventoryTransport,
) (http.Handler, error) {
	expected, err := pd.HostInventoryBindingDigest(binding, clusterScope)
	if err != nil || transport == nil || transport.client == nil || expected != transport.expectedBinding {
		return nil, errors.New("host inventory console requires matching trusted source binding")
	}
	return newHostInventoryConsoleReadHandler(m, binding, clusterScope, authorize, transport.read)
}

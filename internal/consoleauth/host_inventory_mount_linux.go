package consoleauth

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/httpapi"
)

// HostInventoryConfig is explicit, trusted deployment configuration. The
// caller must independently provision the short-lived user grant publisher,
// trusted directories, read-only mounts and service TLS identity. Do not
// populate it from a browser request or reuse the browser TLS private key.
type HostInventoryConfig struct {
	Binding      pd.InventoryPoolBinding
	ClusterScope string
	GrantPath    string
	PublisherUID uint32
	ReaderGID    uint32
	SourceOrigin string
	Roots        *x509.CertPool
	Identity     tls.Certificate
	Timeout      time.Duration
}

// NewHandlerWithHostInventory opts into the Linux Host Inventory route on the
// existing HTTPS session manager. Optional GPU references retain their existing
// authorization path. Missing or invalid configuration fails startup; there is
// no fallback to unverified data, shared publisher UID or service authorization.
// This is a composition API, not a grant issuer or a production enablement.
func NewHandlerWithHostInventory(cfg Config, reader httpapi.ObservationReader, references httpapi.GPUReferenceReader, resourceName string, source HostInventoryConfig) (http.Handler, error) {
	var gpu *gpuReferenceBinding
	if references != nil || resourceName != "" {
		gpu = &gpuReferenceBinding{reader: references, resourceName: resourceName}
	}
	return newHandlerWithHostInventory(cfg, reader, gpu, func(m *Manager) (http.Handler, error) {
		digest, err := pd.HostInventoryBindingDigest(source.Binding, source.ClusterScope)
		if err != nil {
			return nil, errHostInventoryUserGrant
		}
		grant, err := newHostInventoryUserGrantFile(source.GrantPath, source.PublisherUID, source.ReaderGID, source.Binding, source.ClusterScope, m.cfg.Now)
		if err != nil {
			return nil, err
		}
		transport, err := newHostInventoryTransport(source.SourceOrigin, source.Roots, source.Identity, source.Timeout, digest)
		if err != nil {
			return nil, err
		}
		handler, err := newBoundHostInventoryConsoleReadHandler(m, source.Binding, source.ClusterScope, grant.read, transport)
		if err != nil {
			return nil, err
		}
		m.hostInventoryScope = fixedHostInventorySessionScope(source.Binding, source.ClusterScope)
		return handler, nil
	})
}

func fixedHostInventorySessionScope(binding pd.InventoryPoolBinding, clusterScope string) *hostInventorySessionScope {
	return &hostInventorySessionScope{
		TenantID: binding.Scope.Tenant, ProjectID: binding.Scope.Project, PoolID: binding.Scope.Pool, ProviderID: binding.ProviderID,
		ClusterScope: clusterScope, ClusterUID: binding.ClusterUID, ModelID: binding.Scope.Model, GPUID: binding.Scope.GPU, ShapeID: binding.Scope.Shape, FabricID: binding.Scope.Fabric,
	}
}

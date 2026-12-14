package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/consoleauth"
	"github.com/avaargsh/compute-control-panel/internal/httpapi"
)

// Credentials must reside in deployment-controlled directories. This local
// preflight bounds reads but does not establish directory or mount authority.
func readHostInventoryCredential(path string) ([]byte, error) {
	const limit = 256 << 10
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit {
		return nil, errHostInventoryCredentials
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errHostInventoryCredentials
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) == 0 || len(data) > limit {
		return nil, errHostInventoryCredentials
	}
	return data, nil
}

func newHostInventoryAPI(cfg liveConfig, reader httpapi.ObservationReader, references httpapi.GPUReferenceReader) (http.Handler, error) {
	c := cfg.HostInventory
	if !c.Enabled || c.validate(cfg.UIEnabled, cfg.ReactUIEnabled) != nil || c.ClusterScope != cfg.Inventory.ClusterID || c.Origin == cfg.Auth.Origin {
		return nil, errors.New("Host Inventory requires explicit matching cluster scope and independent service origin")
	}
	uid, err := hostInventoryNumericID(c.PublisherUID)
	if err != nil {
		return nil, err
	}
	gid, err := hostInventoryNumericID(c.ReaderGID)
	if err != nil {
		return nil, err
	}
	ca, err := readHostInventoryCredential(c.CAFile)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, errHostInventoryCredentials
	}
	certPEM, err := readHostInventoryCredential(c.CertFile)
	if err != nil {
		return nil, err
	}
	keyPEM, err := readHostInventoryCredential(c.KeyFile)
	if err != nil {
		return nil, err
	}
	identity, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil || !hostInventoryDistinctTLSKeys(cfg.browserCertificate, identity) {
		return nil, errHostInventoryCredentials
	}
	binding := pd.InventoryPoolBinding{
		Scope: pd.Scope{
			Tenant: cfg.Auth.TenantID, Project: cfg.Auth.ProjectID, Pool: c.Pool,
			Model: c.Model, GPU: c.GPU, Shape: c.Shape, Fabric: c.Fabric,
		},
		ProviderID: c.Provider, ClusterUID: c.ClusterUID,
	}
	return consoleauth.NewHandlerWithHostInventory(cfg.Auth, reader, references, cfg.Reference.Resource, consoleauth.HostInventoryConfig{
		Binding: binding, ClusterScope: c.ClusterScope,
		GrantPath: c.GrantFile, PublisherUID: uid, ReaderGID: gid,
		SourceOrigin: c.Origin, Roots: roots, Identity: identity, Timeout: 5 * time.Second,
	})
}

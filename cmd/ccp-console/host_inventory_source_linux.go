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
	"golang.org/x/sys/unix"
)

// Credentials must reside in deployment-controlled directories. Reject
// symlinks at every path component and special files without blocking.
// A stable opened file is not proof of directory, ACL or mount authority.
func readHostInventoryCredential(path string) ([]byte, error) {
	const limit = 256 << 10
	open := func(flags uint64) (int, error) {
		return unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{Flags: flags, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS})
	}
	fd, err := open(unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NONBLOCK)
	if err != nil {
		return nil, errHostInventoryCredentials
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	valid := func(info os.FileInfo) bool {
		return info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= limit
	}
	before, err := f.Stat()
	if err != nil || !valid(before) {
		return nil, errHostInventoryCredentials
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) != before.Size() {
		return nil, errHostInventoryCredentials
	}
	after, err := f.Stat()
	if err != nil || !valid(after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return nil, errHostInventoryCredentials
	}
	currentFD, err := open(unix.O_PATH | unix.O_CLOEXEC)
	if err != nil {
		return nil, errHostInventoryCredentials
	}
	current := os.NewFile(uintptr(currentFD), path)
	defer current.Close()
	info, err := current.Stat()
	if err != nil || !valid(info) || !os.SameFile(after, info) || info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) {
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

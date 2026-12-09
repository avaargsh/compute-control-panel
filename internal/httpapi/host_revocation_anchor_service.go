package httpapi

import (
	"bytes"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// HostRevocationAnchorServiceConfig is the explicit composition input for
// the independent signer process. Its signing key is distinct from the host
// CA and its listener accepts only the separately pinned runtime client.
type HostRevocationAnchorServiceConfig struct {
	HostIssuerCAPEM     []byte
	AnchorPrivateKeyPEM []byte
	AnchorScope         string
	Listener            HostRevocationAnchorListenerOptions
}

// HostRevocationAnchorServiceDependencies requires the publisher capability,
// not a read-only runtime adapter. Callers should supply a database adapter
// created only after validating the dedicated publisher login.
type HostRevocationAnchorServiceDependencies struct {
	CheckpointAuthority hostidentity.HostRevocationCheckpointAuthority
	Now                 func() time.Time
}

// NewHostRevocationAnchorService composes a dedicated signer and its isolated
// mTLS listener. It does not bind a socket, contact PostgreSQL, or start a
// goroutine; Serve remains the explicit process lifecycle boundary.
func NewHostRevocationAnchorService(cfg HostRevocationAnchorServiceConfig, deps HostRevocationAnchorServiceDependencies) (*HostRevocationAnchorListener, error) {
	if missingProviderManagementDependency(deps.CheckpointAuthority) || deps.Now == nil ||
		cfg.AnchorScope == "" || cfg.Listener.Scope != cfg.AnchorScope ||
		cfg.Listener.ClientRoots == nil || cfg.Listener.ClientLeaf == ([32]byte{}) ||
		cfg.Listener.AttemptTimeout <= 0 || cfg.Listener.AttemptTimeout > 10*time.Second ||
		cfg.Listener.ShutdownTimeout <= 0 || cfg.Listener.ShutdownTimeout > 30*time.Second {
		return nil, errors.New("invalid independent anchor service dependencies or lifecycle configuration")
	}
	if _, err := tls.X509KeyPair(cfg.Listener.CertificatePEM, cfg.Listener.PrivateKeyPEM); err != nil {
		return nil, errors.New("invalid dedicated authority TLS identity")
	}
	_, issuers, err := parseHostServiceIssuers(cfg.HostIssuerCAPEM, deps.Now())
	if err != nil {
		return nil, err
	}
	key, err := parseHostRevocationAnchorPrivateKey(cfg.AnchorPrivateKeyPEM)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	publicKey := key.Public().(ed25519.PublicKey)
	for _, issuer := range issuers {
		if caKey, ok := issuer.PublicKey.(ed25519.PublicKey); ok && bytes.Equal(caKey, publicKey) {
			return nil, errors.New("anchor signing key must be independent of host CA")
		}
	}
	signer, err := hostidentity.NewHostRevocationAnchorSigner(
		deps.CheckpointAuthority, key, cfg.AnchorScope, issuers, deps.Now,
	)
	if err != nil {
		return nil, errors.New("invalid independent anchor signer configuration")
	}
	return NewHostRevocationAnchorListener(signer, cfg.Listener)
}

func parseHostRevocationAnchorPrivateKey(raw []byte) (ed25519.PrivateKey, error) {
	invalid := errors.New("invalid independent anchor private key")
	if len(raw) == 0 || len(raw) > 4096 {
		return nil, invalid
	}
	raw = bytes.TrimSpace(raw)
	if !bytes.HasPrefix(raw, []byte("-----BEGIN PRIVATE KEY-----")) {
		return nil, invalid
	}
	block, rest := pem.Decode(raw)
	if block == nil || block.Type != "PRIVATE KEY" || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return nil, invalid
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := parsed.(ed25519.PrivateKey)
	if err != nil || !ok || len(key) != ed25519.PrivateKeySize ||
		!bytes.Equal(key, ed25519.NewKeyFromSeed(key[:ed25519.SeedSize])) {
		return nil, invalid
	}
	return append(ed25519.PrivateKey(nil), key...), nil
}

package httpapi

import (
	"bytes"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// HostSessionServiceConfig is the explicit input to an unmounted service
// composition root. This candidate supports dedicated self-signed host CA
// issuers only; each configured root is also a mandatory CRL issuer.
// Material must be supplied by the caller's trusted configuration loader.
type HostSessionServiceConfig struct {
	HostIssuerCAPEM    []byte
	AnchorPublicKeyPEM []byte
	TrustDomain        string
	AnchorScope        string
	MaxObservationAge  time.Duration
	Listener           HostSessionListenerOptions
}

// HostSessionServiceDependencies deliberately omits publisher credentials
// and authority signing keys. The caller must enforce independent authority
// transport, restricted database identities and exclusive dependency ownership.
type HostSessionServiceDependencies struct {
	CheckpointReader hostidentity.HostRevocationCheckpointReader
	AnchorSource     hostidentity.HostRevocationSignedAnchorSource
	Repository       HostSessionIngressRepository
	Now              func() time.Time
}

// NewHostSessionService validates explicit trust material and lifecycle
// budgets before constructing a new initially unready runtime. It neither
// contacts an authority nor binds a socket, and never falls back to system
// roots, static CRLs, implicit keys or a privileged publisher adapter.
func NewHostSessionService(cfg HostSessionServiceConfig, deps HostSessionServiceDependencies) (*HostSessionListener, error) {
	if missingProviderManagementDependency(deps.CheckpointReader) ||
		missingProviderManagementDependency(deps.AnchorSource) ||
		missingProviderManagementDependency(deps.Repository) || deps.Now == nil {
		return nil, errors.New("host service requires explicit reader, anchor source, repository and clock")
	}
	if _, writable := deps.CheckpointReader.(hostidentity.HostRevocationCheckpointAuthority); writable {
		return nil, errors.New("host service requires a read-only checkpoint adapter")
	}
	interval, attempt := cfg.Listener.RefreshInterval, cfg.Listener.RefreshAttempt
	if cfg.MaxObservationAge <= 0 || interval <= 0 || attempt <= 0 ||
		interval >= cfg.MaxObservationAge || attempt >= cfg.MaxObservationAge-interval ||
		cfg.Listener.ShutdownTimeout <= 0 {
		return nil, errors.New("invalid host service lifecycle budgets")
	}
	roots, issuers, err := parseHostServiceIssuers(cfg.HostIssuerCAPEM, deps.Now())
	if err != nil {
		return nil, err
	}
	key, err := parseHostServiceAnchorKey(cfg.AnchorPublicKeyPEM)
	if err != nil {
		return nil, err
	}
	for _, issuer := range issuers {
		if caKey, ok := issuer.PublicKey.(ed25519.PublicKey); ok && bytes.Equal(caKey, key) {
			return nil, errors.New("anchor key must be independent of host CA")
		}
	}
	runtime, err := hostidentity.NewHostRevocationRuntime(deps.CheckpointReader, deps.AnchorSource, key,
		cfg.AnchorScope, issuers, cfg.MaxObservationAge, deps.Now)
	if err != nil {
		return nil, errors.New("invalid host service authority configuration")
	}
	listener, err := NewHostSessionListener(HostSessionIngressDependencies{
		HostTrustRoots: roots, HostTrustDomain: cfg.TrustDomain, HostRevocationRuntime: runtime,
		Now: deps.Now, Repository: deps.Repository,
	}, cfg.Listener)
	if err != nil {
		return nil, err
	}
	return listener, nil
}

func parseHostServiceIssuers(raw []byte, now time.Time) (*x509.CertPool, []*x509.Certificate, error) {
	invalid := errors.New("invalid dedicated host issuer CA bundle")
	if len(raw) == 0 || len(raw) > 64*1024 || now.IsZero() {
		return nil, nil, invalid
	}
	roots := x509.NewCertPool()
	var issuers []*x509.Certificate
	seen := make(map[string]bool)
	for raw = bytes.TrimSpace(raw); len(raw) > 0; raw = bytes.TrimSpace(raw) {
		if len(issuers) >= 8 || !bytes.HasPrefix(raw, []byte("-----BEGIN CERTIFICATE-----")) {
			return nil, nil, invalid
		}
		block, rest := pem.Decode(raw)
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return nil, nil, invalid
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !cert.IsCA || !cert.BasicConstraintsValid ||
			cert.KeyUsage&x509.KeyUsageCertSign == 0 || cert.KeyUsage&x509.KeyUsageCRLSign == 0 ||
			!bytes.Equal(cert.RawSubject, cert.RawIssuer) || cert.CheckSignatureFrom(cert) != nil ||
			now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) ||
			seen[string(cert.RawSubject)] || len(cert.SubjectKeyId) == 0 {
			return nil, nil, invalid
		}
		seen[string(cert.RawSubject)] = true
		roots.AddCert(cert)
		issuers = append(issuers, cert)
		raw = rest
	}
	if len(issuers) == 0 {
		return nil, nil, invalid
	}
	return roots, issuers, nil
}

func parseHostServiceAnchorKey(raw []byte) (ed25519.PublicKey, error) {
	invalid := errors.New("invalid independent anchor public key")
	if len(raw) == 0 || len(raw) > 4096 {
		return nil, invalid
	}
	raw = bytes.TrimSpace(raw)
	if !bytes.HasPrefix(raw, []byte("-----BEGIN PUBLIC KEY-----")) {
		return nil, invalid
	}
	block, rest := pem.Decode(raw)
	if block == nil || block.Type != "PUBLIC KEY" || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return nil, invalid
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	pub, ok := key.(ed25519.PublicKey)
	if err != nil || !ok || len(pub) != ed25519.PublicKeySize {
		return nil, invalid
	}
	return pub, nil
}

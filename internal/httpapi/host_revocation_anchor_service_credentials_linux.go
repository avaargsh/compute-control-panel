//go:build linux

package httpapi

import (
	"bytes"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"time"

	"crypto/sha256"
	"crypto/x509"

	"golang.org/x/sys/unix"
)

// NewHostRevocationAnchorServiceFromDirectory loads a fixed, protected Linux
// credential layout. The final directory and files cannot be symlinks;
// ancestor paths and the mount namespace remain operator trust boundaries.
// No private key bytes are returned to the caller.
func NewHostRevocationAnchorServiceFromDirectory(dir string, cfg HostRevocationAnchorServiceConfig, deps HostRevocationAnchorServiceDependencies) (*HostRevocationAnchorListener, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" ||
		len(cfg.HostIssuerCAPEM) != 0 || len(cfg.AnchorPrivateKeyPEM) != 0 ||
		len(cfg.Listener.CertificatePEM) != 0 || len(cfg.Listener.PrivateKeyPEM) != 0 ||
		cfg.Listener.ClientRoots != nil || cfg.Listener.ClientLeaf != ([sha256.Size]byte{}) ||
		missingProviderManagementDependency(deps.CheckpointAuthority) || deps.Now == nil {
		return nil, errors.New("authority service requires a dedicated absolute credential directory and no inline material")
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, errors.New("authority credential directory unavailable")
	}
	defer unix.Close(fd)
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil ||
		(info.Uid != 0 && info.Uid != uint32(os.Geteuid())) || info.Mode&0o022 != 0 {
		return nil, errors.New("unsafe authority credential directory ownership or permissions")
	}
	cfg.HostIssuerCAPEM, err = readHostCredentialFile(fd, "host-ca.pem", 65536, false)
	if err != nil {
		return nil, err
	}
	cfg.AnchorPrivateKeyPEM, err = readHostCredentialFile(fd, "anchor-private.pem", 4096, true)
	if err != nil {
		return nil, err
	}
	defer clear(cfg.AnchorPrivateKeyPEM)
	cfg.Listener.CertificatePEM, err = readHostCredentialFile(fd, "tls-cert.pem", 65536, false)
	if err != nil {
		return nil, err
	}
	cfg.Listener.PrivateKeyPEM, err = readHostCredentialFile(fd, "tls-key.pem", 65536, true)
	if err != nil {
		return nil, err
	}
	defer clear(cfg.Listener.PrivateKeyPEM)
	clientCAPEM, err := readHostCredentialFile(fd, "client-ca.pem", 65536, false)
	if err != nil {
		return nil, err
	}
	clientLeafRaw, err := readHostCredentialFile(fd, "client-leaf.sha256", 128, false)
	if err != nil {
		return nil, err
	}
	cfg.Listener.ClientRoots, err = parseHostAnchorClientRoots(clientCAPEM, deps.Now())
	if err != nil {
		return nil, err
	}
	cfg.Listener.ClientLeaf, err = parseHostAnchorClientLeaf(clientLeafRaw)
	if err != nil {
		return nil, err
	}
	return NewHostRevocationAnchorService(cfg, deps)
}

func parseHostAnchorClientRoots(raw []byte, now time.Time) (*x509.CertPool, error) {
	invalid := errors.New("invalid dedicated authority client CA bundle")
	if len(raw) == 0 || len(raw) > 65536 || now.IsZero() {
		return nil, invalid
	}
	roots := x509.NewCertPool()
	seen := make(map[string]bool)
	count := 0
	for raw = bytes.TrimSpace(raw); len(raw) > 0; raw = bytes.TrimSpace(raw) {
		if count >= 8 || !bytes.HasPrefix(raw, []byte("-----BEGIN CERTIFICATE-----")) {
			return nil, invalid
		}
		block, rest := pem.Decode(raw)
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return nil, invalid
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !cert.IsCA || !cert.BasicConstraintsValid ||
			cert.KeyUsage&x509.KeyUsageCertSign == 0 ||
			!bytes.Equal(cert.RawSubject, cert.RawIssuer) || cert.CheckSignatureFrom(cert) != nil ||
			now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) ||
			seen[string(cert.RawSubject)] || len(cert.SubjectKeyId) == 0 {
			return nil, invalid
		}
		seen[string(cert.RawSubject)] = true
		roots.AddCert(cert)
		count++
		raw = rest
	}
	if count == 0 {
		return nil, invalid
	}
	return roots, nil
}

func parseHostAnchorClientLeaf(raw []byte) ([sha256.Size]byte, error) {
	var leaf [sha256.Size]byte
	invalid := errors.New("invalid pinned authority client leaf digest")
	raw = bytes.TrimSpace(raw)
	if len(raw) != hex.EncodedLen(len(leaf)) {
		return leaf, invalid
	}
	decoded, err := hex.DecodeString(string(raw))
	if err != nil || len(decoded) != len(leaf) {
		return leaf, invalid
	}
	copy(leaf[:], decoded)
	if leaf == ([sha256.Size]byte{}) {
		return [sha256.Size]byte{}, invalid
	}
	return leaf, nil
}

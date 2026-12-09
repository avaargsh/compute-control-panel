package httpapi

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// NewHostSessionServiceFromDirectory loads a fixed Linux credential layout
// from a trusted, locally provisioned directory. The final directory and
// files must not be symlinks. Ancestor paths and the mount namespace are
// operator trust boundaries. This is not a live-rotation or Kubernetes
// projected-secret loader. Material is never returned to the caller.
func NewHostSessionServiceFromDirectory(dir string, cfg HostSessionServiceConfig, deps HostSessionServiceDependencies) (*HostSessionListener, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" ||
		len(cfg.HostIssuerCAPEM) != 0 || len(cfg.AnchorPublicKeyPEM) != 0 ||
		len(cfg.Listener.CertificatePEM) != 0 || len(cfg.Listener.PrivateKeyPEM) != 0 {
		return nil, errors.New("host service requires a dedicated absolute credential directory and no inline material")
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, errors.New("host credential directory unavailable")
	}
	defer unix.Close(fd)
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil ||
		(info.Uid != 0 && info.Uid != uint32(os.Geteuid())) || info.Mode&0o022 != 0 {
		return nil, errors.New("unsafe host credential directory ownership or permissions")
	}
	cfg.HostIssuerCAPEM, err = readHostCredentialFile(fd, "host-ca.pem", 65536, false)
	if err != nil {
		return nil, err
	}
	cfg.AnchorPublicKeyPEM, err = readHostCredentialFile(fd, "anchor-public.pem", 4096, false)
	if err != nil {
		return nil, err
	}
	cfg.Listener.CertificatePEM, err = readHostCredentialFile(fd, "tls-cert.pem", 65536, false)
	if err != nil {
		return nil, err
	}
	cfg.Listener.PrivateKeyPEM, err = readHostCredentialFile(fd, "tls-key.pem", 65536, true)
	if err != nil {
		return nil, err
	}
	defer clear(cfg.Listener.PrivateKeyPEM)
	return NewHostSessionService(cfg, deps)
}

// File names are fixed by the composition root, never request-supplied.
// Check the opened descriptor rather than a pathname preflight. Nonblocking
// open prevents a substituted FIFO from holding startup indefinitely.
func readHostCredentialFile(dir int, name string, limit int64, private bool) ([]byte, error) {
	invalid := errors.New("invalid host credential file: " + name)
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, invalid
	}
	file := os.NewFile(uintptr(fd), name)
	if file == nil {
		_ = unix.Close(fd)
		return nil, invalid
	}
	defer file.Close()
	var before, after unix.Stat_t
	if err := unix.Fstat(fd, &before); err != nil || before.Mode&unix.S_IFMT != unix.S_IFREG ||
		before.Nlink != 1 || (before.Uid != 0 && before.Uid != uint32(os.Geteuid())) ||
		before.Mode&0o022 != 0 || before.Size <= 0 || before.Size > limit {
		return nil, invalid
	}
	if private && (before.Mode&0o077 != 0 || before.Mode&0o400 == 0) {
		return nil, invalid
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) != before.Size || int64(len(data)) > limit ||
		unix.Fstat(fd, &after) != nil || before.Mode != after.Mode || before.Uid != after.Uid ||
		before.Nlink != after.Nlink || before.Size != after.Size ||
		before.Mtim != after.Mtim || before.Ctim != after.Ctim {
		if private {
			clear(data)
		}
		return nil, invalid
	}
	return data, nil
}

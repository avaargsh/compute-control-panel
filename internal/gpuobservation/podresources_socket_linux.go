package gpuobservation

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// DialPodResourcesSocket connects to a configured filesystem Unix stream socket
// and checks the Linux peer UID before returning the connection. The caller must
// supply the path and expected UID from trusted local configuration. Parent
// directories and mount/user namespaces must be controlled by the deployment.
// A matching UID is not proof of kubelet identity, Node UID, or RPC semantics.
func DialPodResourcesSocket(ctx context.Context, path string, expectedUID uint32) (net.Conn, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errors.New("PodResources socket requires a clean absolute path")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	before, err := os.Lstat(path)
	if err != nil || before.Mode()&os.ModeSocket == 0 {
		return nil, errors.New("PodResources endpoint is not a filesystem socket")
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("PodResources dial: %w", err)
	}
	fail := func(err error) (net.Conn, error) {
		conn.Close()
		return nil, err
	}
	unix, ok := conn.(*net.UnixConn)
	if !ok {
		return fail(errors.New("unexpected PodResources connection type"))
	}
	raw, err := unix.SyscallConn()
	if err != nil {
		return fail(err)
	}
	var credential *syscall.Ucred
	var credentialErr error
	if err := raw.Control(func(fd uintptr) {
		credential, credentialErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return fail(err)
	}
	if credentialErr != nil || credential == nil || credential.Pid <= 0 || credential.Uid != expectedUID {
		return fail(errors.New("PodResources peer credential mismatch"))
	}
	after, err := os.Lstat(path)
	if err != nil || after.Mode()&os.ModeSocket == 0 || !os.SameFile(before, after) {
		return fail(errors.New("PodResources endpoint changed during dial"))
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	return conn, nil
}

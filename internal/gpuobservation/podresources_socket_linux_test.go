package gpuobservation

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestDialPodResourcesSocketPeer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kubelet.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	conn, err := DialPodResourcesSocket(context.Background(), path, uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	peer, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if _, err := peer.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	var buf [2]byte
	if _, err := io.ReadFull(conn, buf[:]); err != nil || string(buf[:]) != "ok" {
		t.Fatalf("socket data=%q err=%v", buf, err)
	}
	if bad, err := DialPodResourcesSocket(context.Background(), path, uint32(os.Geteuid())^1); err == nil {
		bad.Close()
		t.Fatal("accepted unexpected peer UID")
	}
}

func TestDialPodResourcesSocketRejectsInvalidEndpoint(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kubelet.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	link := filepath.Join(dir, "link.sock")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "regular")
	if err := os.WriteFile(file, []byte("not a socket"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"", "kubelet.sock", link, file, filepath.Join(dir, "missing"), dir + "/./kubelet.sock"} {
		if conn, err := DialPodResourcesSocket(context.Background(), invalid, uint32(os.Geteuid())); err == nil {
			conn.Close()
			t.Errorf("accepted endpoint %q", invalid)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if conn, err := DialPodResourcesSocket(ctx, path, uint32(os.Geteuid())); err == nil {
		conn.Close()
		t.Fatal("accepted canceled context")
	}
}

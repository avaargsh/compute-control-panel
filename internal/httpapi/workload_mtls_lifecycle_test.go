package httpapi

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestP03WorkloadMTLSLifecycle(t *testing.T) {
	for _, mode := range []string{"cancel", "invalid configuration", "pre-canceled", "listener failure"} {
		t.Run(mode, func(t *testing.T) {
			opts, deps, ready, repo, ca := p03MTLSFixture(t)
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ready.Store(true)
			switch mode {
			case "invalid configuration":
				opts.ClientRoots = nil
			case "pre-canceled":
				cancel()
			case "listener failure":
				_ = ln.Close()
			}
			done := make(chan error, 1)
			go func() { done <- ServeWorkloadMTLS(ctx, ln, ready, deps, opts) }()
			if mode == "cancel" {
				_, _, cert := ca.leaf(t, "spiffe://cluster.local/ns/agent-runtime/sa/runtime", false)
				tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: opts.ClientRoots, MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}}}
				defer tr.CloseIdleConnections()
				client := &http.Client{Transport: tr, Timeout: 3 * time.Second}
				resp, err := client.Get("https://" + ln.Addr().String() + "/api/v1/workloads/workload-001")
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if resp.StatusCode != 200 || repo.calls.Load() != 1 {
					t.Fatalf("initial GET: %d", resp.StatusCode)
				}
				cancel()
			}
			select {
			case err := <-done:
				if mode == "cancel" && err != nil || mode == "pre-canceled" && !errors.Is(err, context.Canceled) || (mode == "invalid configuration" || mode == "listener failure") && err == nil {
					t.Fatalf("unexpected lifecycle result: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("server did not stop")
			}
			if ready.Load() {
				t.Fatal("readiness was not cleared")
			}
			conn, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
			if err == nil {
				conn.Close()
				t.Fatal("listener remained open")
			}
		})
	}
}

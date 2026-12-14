//go:build linux

package consoleauth

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/consoleui"
	"github.com/avaargsh/compute-control-panel/internal/observation"
)

// Stateless observation fixture; actual session, grant-file read, bound
// transport, publication validation, React router and browser are exercised.
// This is NOT production process admission or PostgreSQL/Kubernetes evidence.
type hostBrowserObservationFixture struct{}

func (hostBrowserObservationFixture) ListObservations(_ context.Context, tenant string, projects []string) (observation.Snapshot, error) {
	now := time.Now().UTC()
	return observation.Snapshot{
		DataMode: observation.ModeLive,
		Items: []observation.Record{{
			TenantID: tenant, ProjectID: projects[0],
			Resource: observation.ResourceRef{ClusterID: "cluster-a", Kind: "Node", Name: "browser-host-node", UID: "node-uid", ResourceVersion: "11"},
			Source:   "kubernetes/core/v1/node.status", Condition: observation.ConditionAvailable,
			ObservedAt: now, ExpiresAt: now.Add(time.Minute),
		}},
	}, nil
}

func TestReactLiveHostInventoryChromium(t *testing.T) {
	if os.Getenv("CCP_TEST_REACT_BROWSER") != "1" {
		t.Skip("requires explicit built React Chromium acceptance")
	}
	chrome := os.Getenv("CCP_TEST_CHROME")
	if chrome == "" {
		t.Fatal("CCP_TEST_CHROME must identify installed Chromium")
	}
	binding := pd.InventoryPoolBinding{Scope: pd.Scope{Tenant: "tenant-a", Project: "project-a", Pool: "pool-a", Model: "model-a", GPU: "gpu-a", Shape: "shape-a", Fabric: "fabric-a"}, ProviderID: "provider-a", ClusterUID: "cluster-uid-a"}
	digest, err := pd.HostInventoryBindingDigest(binding, "cluster-a")
	if err != nil {
		t.Fatal(err)
	}
	grantPath := filepath.Join(t.TempDir(), "grant.json")
	publish := func() error {
		now := time.Now().UTC()
		grant := pd.PoolGrantSnapshot{
			GrantID: "private-browser-grant", ClusterScope: "cluster-a", Subject: "ccp-console-admin:admin", Service: "console",
			ProjectVersion: 1, PoolVersion: 1, ProviderVersion: 1,
			Fence:      pd.InventoryRevisionFence{Scope: binding.Scope, ProviderID: binding.ProviderID, ClusterUID: binding.ClusterUID, PoolRevision: 1, TopologyRevision: 1},
			ObservedAt: now, ExpiresAt: now.Add(30 * time.Second),
		}
		raw, err := json.Marshal(hostInventoryUserGrantDocument{Kind: "CCP_HOST_INVENTORY_USER_GRANT_V1", Grant: grant})
		if err != nil {
			return err
		}
		tmp := grantPath + ".next"
		if err := os.WriteFile(tmp, raw, 0640); err != nil {
			return err
		}
		if err := os.Chmod(tmp, 0640); err != nil {
			return err
		}
		return os.Rename(tmp, grantPath)
	}
	// Same-process publisher fixture only: do not weaken production preflight.
	grant := &hostInventoryUserGrantFile{path: grantPath, publisherUID: uint32(os.Geteuid()), readerGID: uint32(os.Getegid()), binding: binding, clusterScope: "cluster-a", now: time.Now}
	roots, serverCert, clientCert := hostTransportTLS(t)
	var calls atomic.Int32
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if r.TLS == nil || r.TLS.Version != tls.VersionTLS13 || len(r.TLS.VerifiedChains) == 0 ||
			r.Method != http.MethodGet || r.URL.Path != "/api/v1/host-inventory" || r.URL.RawQuery != "" {
			t.Error("unexpected upstream request")
			http.Error(w, "fixture failure", 500)
			return
		}
		for _, key := range []string{"Cookie", "Authorization", "X-CCP-CSRF", "Origin", pd.HostInventoryBindingHeader} {
			if r.Header.Get(key) != "" {
				t.Errorf("browser header forwarded: %s", key)
			}
		}
		now := time.Now().UTC()
		expiry := now.Add(5 * time.Second).Format(time.RFC3339Nano)
		items := []map[string]string{}
		if n != 2 {
			items = append(items, map[string]string{
				"host_id": "browser-private-host", "provider_id": "provider-a", "cluster_scope": "cluster-a",
				"node_uid": "browser-private-node-uid", "node_resource_version": "42", "lease_uid": "browser-private-lease",
				"lease_resource_version": "43", "last_recorded_at": now.Add(-2 * time.Second).Format(time.RFC3339Nano),
				"observed_at": now.Add(-time.Second).Format(time.RFC3339Nano), "expires_at": expiry,
			})
		}
		if n == 3 {
			if err := os.Remove(grantPath); err != nil {
				t.Errorf("fixture revocation: %v", err)
				http.Error(w, "fixture failure", 500)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(pd.HostInventoryBindingHeader, digest)
		if err := json.NewEncoder(w).Encode(map[string]any{"kind": "AUTHORIZED_HOST_LIVENESS_EVIDENCE", "items": items, "expires_at": expiry, "physical_gpu_verified": false}); err != nil {
			t.Errorf("fixture response: %v", err)
		}
	}))
	upstream.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, MinVersion: tls.VersionTLS13}
	upstream.StartTLS()
	defer upstream.Close()
	transport, err := newHostInventoryTransport(upstream.URL, roots, clientCert, 5*time.Second, digest)
	if err != nil {
		t.Fatal(err)
	}
	defer transport.client.CloseIdleConnections()

	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	cfg := sessionConfig(t, time.Now)
	cfg.Origin = "https://" + server.Listener.Addr().String()
	api, err := newHandlerWithHostInventory(cfg, hostBrowserObservationFixture{}, nil, func(m *Manager) (http.Handler, error) {
		h, err := newBoundHostInventoryConsoleReadHandler(m, binding, "cluster-a", grant.read, transport)
		if err == nil {
			m.hostInventoryScope = fixedHostInventorySessionScope(binding, "cluster-a")
		}
		return h, err
	})
	if err != nil {
		t.Fatal(err)
	}
	ui, err := consoleui.ReactHandlerWithHostInventory(server.Listener.Addr().String(), "live", os.DirFS("../../web/dist"), api, false)
	if err != nil {
		t.Fatal(err)
	}
	// Publish fixture grant on login, not at Chromium process launch. Actual
	// login and independent grant verification remain in the existing handler.
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/console/login" {
			if err := publish(); err != nil {
				t.Errorf("fixture publication: %v", err)
				http.Error(w, "fixture failure", 500)
				return
			}
		}
		ui.ServeHTTP(w, r)
	})
	server.StartTLS()
	pin := sha256.Sum256(server.Certificate().RawSubjectPublicKeyInfo)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "../../web/tests/host-inventory-handler-smoke.mjs", chrome, server.URL, base64.StdEncoding.EncodeToString(pin[:]))
	output, err := cmd.CombinedOutput()
	const marker = "react_host_inventory_browser=PASS auth=actual grant_file=fixture mtls=actual service=fixture positive=verified empty=verified expiry=verified revocation=verified logout=401 physical_gpu=false"
	if err != nil || !strings.Contains(string(output), marker) || calls.Load() != 3 {
		t.Fatalf("Host Inventory Chromium failed: reads=%d error=%v\n%s", calls.Load(), err, output)
	}
	t.Log(marker)
}

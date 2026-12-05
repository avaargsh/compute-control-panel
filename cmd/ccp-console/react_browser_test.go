package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/consoleauth"
	"github.com/avaargsh/compute-control-panel/internal/consoleui"
	"github.com/avaargsh/compute-control-panel/internal/kubeinventory"
	"golang.org/x/crypto/bcrypt"
)

// This exercises newLiveHandler, the real session manager, HTTP observation
// projection, and Kubernetes TLS/token reader. Only the upstream Nodes are fake.
func TestReactLiveConsoleChromium(t *testing.T) {
	if os.Getenv("CCP_TEST_REACT_BROWSER") != "1" {
		t.Skip("requires explicit built React Chromium acceptance")
	}
	chrome := os.Getenv("CCP_TEST_CHROME")
	if chrome == "" {
		t.Fatal("CCP_TEST_CHROME must identify installed Chromium")
	}
	var calls atomic.Int32
	var offset atomic.Int64
	now := func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/nodes" ||
			r.Header.Get("Authorization") != "Bearer browser-fixture-token" {
			t.Error("unexpected inventory request")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		call := calls.Add(1)
		if call == 2 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if call == 5 {
			offset.Store(int64(6 * time.Minute))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"metadata":{"resourceVersion":"42"},"items":[{"metadata":{"name":"browser-react-node","uid":"uid-react","resourceVersion":"42"},"status":{"conditions":[{"type":"Ready","status":"True"}],"capacity":{"nvidia.com/gpu":"0","huawei.com/Ascend910":"4"},"allocatable":{"nvidia.com/gpu":"0","huawei.com/Ascend910":"3"}}}]}`))
	}))
	defer source.Close()
	dir := t.TempDir()
	ca, token := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "token")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: source.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(token, []byte("browser-fixture-token"), 0600); err != nil {
		t.Fatal(err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte("browser-fixture-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	origin := "https://" + server.Listener.Addr().String()
	api, err := newLiveHandler(liveConfig{
		Auth: consoleauth.Config{
			Username: "admin", PasswordBcryptHash: hash, TenantID: "tenant-a", ProjectID: "project-a",
			Origin: origin, SessionTTL: 5 * time.Minute, Now: now,
		},
		Inventory: kubeinventory.Config{
			APIServer: source.URL, CAFile: ca, TokenFile: token, ClusterID: "cluster-a",
			TenantID: "tenant-a", ProjectID: "project-a", ResourceNames: []string{"nvidia.com/gpu", "huawei.com/Ascend910"},
			ObservationTTL: time.Minute, Timeout: 3 * time.Second,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The actual API-only handler still does not serve UI by default.
	w := httptest.NewRecorder()
	api.ServeHTTP(w, httptest.NewRequest(http.MethodGet, origin+"/", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("default API-only route status=%d", w.Code)
	}
	server.Config.Handler, err = consoleui.ReactHandler(server.Listener.Addr().String(), "live", os.DirFS("../../web/dist"), api)
	if err != nil {
		t.Fatal(err)
	}
	server.StartTLS()
	pin := sha256.Sum256(server.Certificate().RawSubjectPublicKeyInfo)
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "../../web/tests/go-handler-smoke.mjs", chrome, "live", server.URL, base64.StdEncoding.EncodeToString(pin[:]))
	output, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "react_go_live=PASS handler=actual auth=actual inventory=https-fixture expiry=verified physical_gpu=false") {
		t.Fatalf("React Live Chromium failed: calls=%d error=%v\n%s", calls.Load(), err, output)
	}
	if calls.Load() != 5 {
		t.Fatalf("expected five authorized inventory reads across login, retry and expiry, got %d", calls.Load())
	}
	t.Log("react_go_live=PASS handler=actual auth=actual inventory=https-fixture expiry=verified physical_gpu=false")
}

package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/pem"
	"fmt"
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
	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
	"github.com/avaargsh/compute-control-panel/internal/kubeinventory"
	"golang.org/x/crypto/bcrypt"
)

// Inject only the already authenticated reference reader seam. This gives
// the real browser and API coverage with no host kubelet or physical GPU.
type browserReferenceFixture struct {
	t     *testing.T
	calls atomic.Int32
}

func (r *browserReferenceFixture) Read(_ context.Context, tenant string, projects []string, resource string) (gpuobservation.NodeReferenceSummary, error) {
	if tenant != "tenant-a" || len(projects) != 1 || projects[0] != "project-a" || resource != "nvidia.com/gpu" {
		r.t.Error("unexpected trusted reference scope")
	}
	if r.calls.Add(1) == 1 {
		return gpuobservation.NodeReferenceSummary{State: gpuobservation.ReferencesMatched, Counts: &gpuobservation.NodeReferenceCounts{
			SameResourcePluginReferences: 2, NamespaceClaimReferences: 1,
		}}, nil
	}
	return gpuobservation.NodeReferenceSummary{State: gpuobservation.ReferencesStale}, nil
}

// Exercise the actual Live UI, session manager and Kubernetes HTTPS adapter
// in Chromium. The upstream Node object is a fixture, not a real GPU/cluster.
func TestLiveConsoleChromium(t *testing.T) {
	if os.Getenv("CCP_TEST_BROWSER") != "1" {
		t.Skip("requires explicit disposable Chromium browser acceptance")
	}
	chrome := os.Getenv("CCP_TEST_CHROME")
	if chrome == "" {
		t.Fatal("CCP_TEST_CHROME must identify the installed browser")
	}
	var calls atomic.Int32
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/nodes" ||
			r.Header.Get("Authorization") != "Bearer browser-fixture-token" {
			t.Error("unexpected inventory request")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		call := calls.Add(1)
		if call == 4 || call > 8 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		liveNode := `{"metadata":{"name":"browser-live-node","uid":"uid-live","resourceVersion":"42"},"status":{"conditions":[{"type":"Ready","status":"True"}],"capacity":{"nvidia.com/gpu":"4","nvidia.com/mig-1g.10gb":"8","huawei.com/Ascend910":"2"},"allocatable":{"nvidia.com/gpu":"3","nvidia.com/mig-1g.10gb":"6","huawei.com/Ascend910":"1"}}}`
		nodes := []string{liveNode}
		if call == 5 {
			// A verified empty Node list is not an upstream failure.
			nodes = nil
		}
		if call == 2 {
			// Insert 50 earlier records; the original GPU moves to page two.
			nodes = make([]string, 0, 51)
			for i := 0; i < 50; i++ {
				nodes = append(nodes, fmt.Sprintf(`{"metadata":{"name":"aaa-fixture-%02d","uid":"uid-fixture-%02d","resourceVersion":"43"},"status":{"conditions":[{"type":"Ready","status":"True"}],"capacity":{"nvidia.com/gpu":"1"},"allocatable":{"nvidia.com/gpu":"1"}}}`, i, i))
			}
			nodes = append(nodes, strings.ReplaceAll(liveNode, `"42"`, `"43"`))
		}
		_, _ = fmt.Fprintf(w, `{"metadata":{"resourceVersion":"%d"},"items":[%s]}`, 41+call, strings.Join(nodes, ","))
	}))
	defer source.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	token := filepath.Join(dir, "token")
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
	cfg := liveConfig{
		Auth: consoleauth.Config{
			Username: "admin", PasswordBcryptHash: hash, TenantID: "tenant-a", ProjectID: "project-a",
			Origin: origin, SessionTTL: time.Hour, Now: time.Now,
		},
		Inventory: kubeinventory.Config{
			APIServer: source.URL, CAFile: ca, TokenFile: token, ClusterID: "cluster-a",
			TenantID: "tenant-a", ProjectID: "project-a", ResourceNames: []string{"nvidia.com/gpu", "nvidia.com/mig-1g.10gb", "huawei.com/Ascend910"},
			ObservationTTL: time.Minute, Timeout: 3 * time.Second,
		},
	}
	apiOnly, err := newLiveHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	apiOnly.ServeHTTP(w, httptest.NewRequest(http.MethodGet, origin+"/", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("default UI route status=%d", w.Code)
	}
	reader, err := kubeinventory.NewReader(cfg.Inventory)
	if err != nil {
		t.Fatal(err)
	}
	references := &browserReferenceFixture{t: t}
	api, err := consoleauth.NewHandlerWithGPUReferences(cfg.Auth, reader, references, "nvidia.com/gpu")
	if err != nil {
		t.Fatal(err)
	}
	server.Config.Handler, err = consoleui.LiveHandler(server.Listener.Addr().String(), api)
	if err != nil {
		t.Fatal(err)
	}
	server.StartTLS()
	pin := sha256.Sum256(server.Certificate().RawSubjectPublicKeyInfo)
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "browser_smoke.cjs", chrome, server.URL, base64.StdEncoding.EncodeToString(pin[:]))
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Chromium UI test failed: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "live_console_chromium=PASS upstream=fixture physical_gpu=false") || calls.Load() < 8 {
		t.Fatalf("missing browser or source acceptance evidence: calls=%d output=%s", calls.Load(), output)
	}
	if !strings.Contains(string(output), "live_console_empty_recovery=PASS filtered=verified empty=verified retry=verified") {
		t.Fatalf("missing empty-result recovery evidence: %s", output)
	}
	if !strings.Contains(string(output), "live_console_gpu_reference_ui=PASS explicit_read=verified matched_counts=verified stale_cleared=verified physical_gpu=false") || references.calls.Load() != 2 {
		t.Fatalf("missing explicit GPU reference UI evidence: calls=%d output=%s", references.calls.Load(), output)
	}
	t.Log("live_console_gpu_reference_ui=PASS explicit_read=verified matched_counts=verified stale_cleared=verified physical_gpu=false")
	t.Log("live_console_empty_recovery=PASS filtered=verified empty=verified retry=verified")
	t.Log("live_console_chromium=PASS upstream=fixture physical_gpu=false")
}

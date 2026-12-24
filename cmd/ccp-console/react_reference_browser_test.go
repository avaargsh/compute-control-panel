package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/pem"
	"errors"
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

// Only the upstream Node and reference source are fixtures. The browser uses
// the existing Go session, authorization and reference HTTP projection.
type reactBrowserReferenceFixture struct {
	calls  atomic.Int32
	offset *atomic.Int64
}

func (r *reactBrowserReferenceFixture) Read(_ context.Context, tenant string, projects []string, resource string) (gpuobservation.NodeReferenceSummary, error) {
	if tenant != "tenant-a" || len(projects) != 1 || projects[0] != "project-a" || resource != "nvidia.com/gpu" {
		return gpuobservation.NodeReferenceSummary{}, errors.New("unexpected fixture scope")
	}
	switch r.calls.Add(1) {
	case 2:
		return gpuobservation.NodeReferenceSummary{}, errors.New("fixture reference unavailable")
	case 4:
		r.offset.Store(int64(6 * time.Minute))
	}
	return gpuobservation.NodeReferenceSummary{
		State: gpuobservation.ReferencesMatched,
		Counts: &gpuobservation.NodeReferenceCounts{
			SameResourcePluginReferences: 0,
			NamespaceClaimReferences:     17,
		},
	}, nil
}

func TestReactLiveGPUReferencesChromium(t *testing.T) {
	if os.Getenv("CCP_TEST_REACT_BROWSER") != "1" {
		t.Skip("requires explicit built React Chromium acceptance")
	}
	chrome := os.Getenv("CCP_TEST_CHROME")
	if chrome == "" {
		t.Fatal("CCP_TEST_CHROME must identify installed Chromium")
	}
	var offset atomic.Int64
	now := func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/nodes" ||
			r.Header.Get("Authorization") != "Bearer browser-fixture-token" {
			t.Error("unexpected inventory source request")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"metadata":{"resourceVersion":"42"},"items":[{"metadata":{"name":"browser-react-node","uid":"uid-react","resourceVersion":"42"},"status":{"conditions":[{"type":"Ready","status":"True"}],"capacity":{"nvidia.com/gpu":"0"},"allocatable":{"nvidia.com/gpu":"0"}}}]}`))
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
	inventory, err := kubeinventory.NewReader(kubeinventory.Config{
		APIServer: source.URL, CAFile: ca, TokenFile: token, ClusterID: "cluster-a",
		TenantID: "tenant-a", ProjectID: "project-a", ResourceNames: []string{"nvidia.com/gpu"},
		ObservationTTL: time.Minute, Timeout: 3 * time.Second, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte("browser-fixture-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	reader := &reactBrowserReferenceFixture{offset: &offset}
	api, err := consoleauth.NewHandlerWithGPUReferences(consoleauth.Config{
		Username: "admin", PasswordBcryptHash: hash, TenantID: "tenant-a", ProjectID: "project-a",
		Origin: "https://" + server.Listener.Addr().String(), SessionTTL: 5 * time.Minute, Now: now,
	}, inventory, reader, "nvidia.com/gpu")
	if err != nil {
		t.Fatal(err)
	}
	server.Config.Handler, err = consoleui.ReactHandlerWithGPUReferences(server.Listener.Addr().String(), "live", os.DirFS("../../web/dist"), api)
	if err != nil {
		t.Fatal(err)
	}
	server.StartTLS()
	pin := sha256.Sum256(server.Certificate().RawSubjectPublicKeyInfo)
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "../../web/tests/reference-handler-smoke.mjs", chrome, server.URL, base64.StdEncoding.EncodeToString(pin[:]))
	output, err := cmd.CombinedOutput()
	const marker = "react_gpu_reference_browser=PASS auth=actual reference=fixture positive=verified denial=verified expiry=verified logout=401 physical_gpu=false"
	if err != nil || !strings.Contains(string(output), marker) || reader.calls.Load() != 4 {
		t.Fatalf("reference Chromium failed: reads=%d error=%v\n%s", reader.calls.Load(), err, output)
	}
	t.Log(marker)
}

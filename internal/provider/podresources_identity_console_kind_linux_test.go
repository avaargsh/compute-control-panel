package provider_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/consoleauth"
	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
	"github.com/avaargsh/compute-control-panel/internal/httpapi"
	"github.com/avaargsh/compute-control-panel/internal/kubeinventory"
	"golang.org/x/crypto/bcrypt"
)

// This probe exercises the opt-in TLS route against the same disposable
// Kubernetes API, scoped ServiceAccount and local kubelet as the DRA smoke.
// The claim is simulated; the response is advisory, not physical GPU evidence.
func TestKindConsoleGPUReferenceTLS(t *testing.T) {
	if os.Getenv("CCP_TEST_DISPOSABLE_IDENTITY") != "1" {
		t.Skip("requires disposable Kind API and simulated DRA driver")
	}
	for _, key := range []string{"CCP_IDENTITY_API", "CCP_IDENTITY_CA", "CCP_IDENTITY_TOKEN", "CCP_IDENTITY_NODE", "CCP_IDENTITY_NODE_UID", "CCP_IDENTITY_NAMESPACE", "CCP_IDENTITY_CLAIM"} {
		if os.Getenv(key) == "" {
			t.Fatalf("missing fixture variable %s", key)
		}
	}
	const resource = "ccp-smoke.example/gpu"
	const tenant, project = "kind-tenant", "kind-project"
	const path = "/api/v1/gpu-references"
	if os.Getenv("CCP_IDENTITY_NAMESPACE") != "ccp-kueue-smoke" {
		t.Fatal("unexpected simulated DRA namespace")
	}
	source := &consoleKindPodResources{
		live: gpuobservation.NewPodResourcesGRPCReader("/var/lib/kubelet/pod-resources/kubelet.sock", 0),
	}
	reader, err := kubeinventory.NewNodeReferenceReader(kubeinventory.Config{
		APIServer: os.Getenv("CCP_IDENTITY_API"), CAFile: os.Getenv("CCP_IDENTITY_CA"),
		TokenFile: os.Getenv("CCP_IDENTITY_TOKEN"), ClusterID: "disposable-kind",
		TenantID: tenant, ProjectID: project, ResourceNames: []string{resource},
		Timeout: 10 * time.Second, ObservationTTL: 30 * time.Second,
	}, kubeinventory.NodeReferenceBinding{
		NodeName: os.Getenv("CCP_IDENTITY_NODE"), NodeUID: os.Getenv("CCP_IDENTITY_NODE_UID"),
		Namespace: os.Getenv("CCP_IDENTITY_NAMESPACE"),
	}, source)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte("disposable-kind-test-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	origin := "https://" + server.Listener.Addr().String()
	handler, err := consoleauth.NewHandlerWithGPUReferences(consoleauth.Config{
		Username: "kind-admin", PasswordBcryptHash: hash, TenantID: tenant, ProjectID: project,
		Origin: origin, SessionTTL: 10 * time.Minute, Now: time.Now,
	}, unusedConsoleObservationReader{}, reader, resource)
	if err != nil {
		t.Fatal(err)
	}
	server.Config.Handler = handler
	server.StartTLS()
	client := server.Client()
	client.Timeout = 15 * time.Second
	request := func(method, endpoint, body string, cookie *http.Cookie, csrf string) (int, []byte, []*http.Cookie) {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+endpoint, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", origin)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if csrf != "" {
			req.Header.Set("X-CCP-CSRF", csrf)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, data, resp.Cookies()
	}
	if code, _, _ := request("GET", path, "", nil, ""); code != 401 || source.calls.Load() != 0 {
		t.Fatalf("anonymous request code=%d calls=%d", code, source.calls.Load())
	}
	code, _, cookies := request("POST", "/api/v1/console/login", "{\"username\":\"kind-admin\",\"password\":\"disposable-kind-test-password\"}", nil, "")
	if code != 200 || len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly {
		t.Fatalf("login code=%d", code)
	}
	cookie := cookies[0]
	if code, _, _ := request("GET", path+"?project=other", "", cookie, ""); code != 400 || source.calls.Load() != 0 {
		t.Fatalf("scope injection code=%d calls=%d", code, source.calls.Load())
	}
	if code, _, _ := request("POST", path, "", cookie, ""); code != 405 || source.calls.Load() != 0 {
		t.Fatalf("mutation code=%d calls=%d", code, source.calls.Load())
	}
	code, body, _ := request("GET", path, "", cookie, "")
	var view struct {
		State  gpuobservation.ReferenceState `json:"state"`
		Counts *struct {
			Plugin int `json:"same_resource_plugin_references"`
			Claims int `json:"namespace_claim_references"`
		} `json:"counts"`
	}
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.DisallowUnknownFields()
	if code != 200 || decoder.Decode(&view) != nil || view.State != gpuobservation.ReferencesMatched ||
		view.Counts == nil || view.Counts.Plugin != 0 || view.Counts.Claims < 1 || source.calls.Load() != 1 {
		t.Fatalf("real scoped read code=%d state=%s calls=%d", code, view.State, source.calls.Load())
	}
	code, body, _ = request("GET", "/api/v1/console/session", "", cookie, "")
	var session struct {
		CSRF string `json:"csrf_token"`
	}
	if code != 200 || json.Unmarshal(body, &session) != nil || session.CSRF == "" {
		t.Fatal("session status failed")
	}
	if code, _, _ := request("POST", "/api/v1/console/logout", "", cookie, session.CSRF); code != 204 {
		t.Fatalf("logout code=%d", code)
	}
	if code, _, _ := request("GET", path, "", cookie, ""); code != 401 || source.calls.Load() != 1 {
		t.Fatalf("revoked cookie code=%d calls=%d", code, source.calls.Load())
	}
	t.Log("console_gpu_reference_tls=PASS podresources=real-kubelet dra=simulated no_capacity_authority=true")
}

type unusedConsoleObservationReader struct{}

func (unusedConsoleObservationReader) ListObservations(context.Context, string, []string) (httpapi.ObservationSnapshot, error) {
	return httpapi.ObservationSnapshot{}, errors.New("unrelated observation route not exercised")
}

type consoleKindPodResources struct {
	live  *gpuobservation.PodResourcesGRPCReader
	calls atomic.Int32
}

func (s *consoleKindPodResources) List(ctx context.Context) (*gpuobservation.PodResourcesResponse, error) {
	s.calls.Add(1)
	return s.live.List(ctx)
}

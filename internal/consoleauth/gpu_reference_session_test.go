package consoleauth

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

type sessionReferenceReader struct {
	calls  atomic.Int32
	onRead func()
}

func (r *sessionReferenceReader) Read(_ context.Context, tenant string, projects []string, resource string) (gpuobservation.NodeReferenceSummary, error) {
	r.calls.Add(1)
	if tenant != "tenant-a" || len(projects) != 1 || projects[0] != "project-a" || resource != "nvidia.com/gpu" {
		return gpuobservation.NodeReferenceSummary{State: gpuobservation.ReferencesConflict}, nil
	}
	if r.onRead != nil {
		r.onRead()
	}
	return gpuobservation.NodeReferenceSummary{State: gpuobservation.ReferencesMatched, Counts: &gpuobservation.NodeReferenceCounts{SameResourcePluginReferences: 1}}, nil
}

func TestGPUReferenceSessionTLS(t *testing.T) {
	var clock atomic.Int64
	clock.Store(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	cfg := sessionConfig(t, func() time.Time { return time.Unix(0, clock.Load()).UTC() })
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	cfg.Origin = "https://" + server.Listener.Addr().String()
	var expireDuringRead atomic.Bool
	reader := &sessionReferenceReader{onRead: func() {
		if expireDuringRead.Load() {
			clock.Add(int64(2 * time.Hour))
		}
	}}
	h, err := NewHandlerWithGPUReferences(cfg, &testReader{}, reader, "nvidia.com/gpu")
	if err != nil {
		t.Fatal(err)
	}
	server.Config.Handler = h
	server.StartTLS()
	client := server.Client()
	request := func(method, path, body string, cookie *http.Cookie, csrf string) (int, string, []*http.Cookie) {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", cfg.Origin)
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
		return resp.StatusCode, string(data), resp.Cookies()
	}
	const path = "/api/v1/gpu-references"
	if code, _, _ := request("GET", path, "", nil, ""); code != 401 || reader.calls.Load() != 0 {
		t.Fatalf("anonymous code=%d calls=%d", code, reader.calls.Load())
	}
	login := func() *http.Cookie {
		t.Helper()
		code, _, cookies := request("POST", "/api/v1/console/login", `{"username":"admin","password":"this-is-a-long-test-password"}`, nil, "")
		if code != 200 || len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly {
			t.Fatalf("login failed: %d", code)
		}
		return cookies[0]
	}
	cookie := login()
	if code, body, _ := request("GET", path, "", cookie, ""); code != 200 || !strings.Contains(body, `"same_resource_plugin_references":1`) || reader.calls.Load() != 1 {
		t.Fatalf("authorized read code=%d body=%s calls=%d", code, body, reader.calls.Load())
	}
	if code, _, _ := request("GET", path+"?project=other", "", cookie, ""); code != 400 || reader.calls.Load() != 1 {
		t.Fatalf("scope injection code=%d", code)
	}
	if code, _, _ := request("POST", path, "", cookie, ""); code != 405 || reader.calls.Load() != 1 {
		t.Fatalf("mutation code=%d", code)
	}
	code, body, _ := request("GET", "/api/v1/console/session", "", cookie, "")
	var session struct {
		CSRF string `json:"csrf_token"`
	}
	if code != 200 || json.Unmarshal([]byte(body), &session) != nil || session.CSRF == "" {
		t.Fatal("session status failed")
	}
	if code, _, _ := request("POST", "/api/v1/console/logout", "", cookie, session.CSRF); code != 204 {
		t.Fatalf("logout code=%d", code)
	}
	if code, _, _ := request("GET", path, "", cookie, ""); code != 401 || reader.calls.Load() != 1 {
		t.Fatalf("revoked cookie code=%d", code)
	}
	cookie = login()
	// The read crosses expiry after initial authentication. No counts may escape.
	expireDuringRead.Store(true)
	if code, body, _ := request("GET", path, "", cookie, ""); code != 401 || strings.Contains(body, "counts") || reader.calls.Load() != 2 {
		t.Fatalf("expired cookie code=%d body=%s", code, body)
	}
}

func TestGPUReferenceRouteExplicitOptIn(t *testing.T) {
	cfg := sessionConfig(t, time.Now)
	h, err := NewHandler(cfg, &testReader{})
	if err != nil {
		t.Fatal(err)
	}
	if got := response(h, tlsRequest("GET", "/api/v1/gpu-references", "", "")).Code; got != 404 {
		t.Fatalf("default route mounted: %d", got)
	}
	var nilReader *sessionReferenceReader
	if _, err := NewHandlerWithGPUReferences(cfg, &testReader{}, nilReader, "nvidia.com/gpu"); err == nil {
		t.Fatal("typed-nil reader accepted")
	}
	if _, err := NewHandlerWithGPUReferences(cfg, &testReader{}, &sessionReferenceReader{}, ""); err == nil {
		t.Fatal("missing resource binding accepted")
	}
}

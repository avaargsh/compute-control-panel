package consoleui

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func TestReactGPUReferenceDelegation(t *testing.T) {
	assets := fstest.MapFS{
		"index.html":        {Data: []byte(`<body data-mode="demo">Demo</body>`)},
		"live.html":         {Data: []byte(`<body data-mode="live">Live</body>`)},
		"assets/main-a.js":  {Data: []byte("export {};")},
		"assets/main-a.css": {Data: []byte("body {}")},
	}
	calls := 0
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/api/v1/gpu-references" {
			t.Errorf("unexpected delegated path: %s", r.URL.Path)
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusUnauthorized)
	})
	if _, err := ReactHandlerWithGPUReferences("127.0.0.1:8443", "demo", assets, api); err == nil {
		t.Error("Demo must not opt into Live GPU references")
	}
	for _, tc := range []struct {
		name, mode, method, path, host string
		enabled, secure, delegated     bool
		status                         int
	}{
		{"default live", "live", "GET", "/api/v1/gpu-references", "127.0.0.1:8443", false, true, false, 404},
		{"default demo", "demo", "GET", "/api/v1/gpu-references", "127.0.0.1:8443", false, false, false, 404},
		{"explicit live", "live", "GET", "/api/v1/gpu-references", "127.0.0.1:8443", true, true, true, 401},
		{"plain HTTP", "live", "GET", "/api/v1/gpu-references", "127.0.0.1:8443", true, false, false, 403},
		{"wrong host", "live", "GET", "/api/v1/gpu-references", "other.invalid", true, true, false, 403},
		{"encoded alias", "live", "GET", "/api/v1/gpu-%72eferences", "127.0.0.1:8443", true, true, false, 404},
		{"other API", "live", "GET", "/api/v1/workloads", "127.0.0.1:8443", true, true, false, 404},
		{"method delegated to authority", "live", "POST", "/api/v1/gpu-references", "127.0.0.1:8443", true, true, true, 401},
		{"query delegated to authority", "live", "GET", "/api/v1/gpu-references?project=other", "127.0.0.1:8443", true, true, true, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			constructor := ReactHandler
			if tc.enabled {
				constructor = ReactHandlerWithGPUReferences
			}
			h, err := constructor("127.0.0.1:8443", tc.mode, assets, api)
			if err != nil {
				t.Fatal(err)
			}
			before := calls
			r := httptest.NewRequest(tc.method, tc.path, nil)
			r.Host = tc.host
			if tc.secure {
				r.TLS = &tls.ConnectionState{}
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			wantCalls := 0
			if tc.delegated {
				wantCalls = 1
			}
			if w.Code != tc.status || calls-before != wantCalls {
				t.Fatalf("status=%d calls=%d; want %d/%d", w.Code, calls-before, tc.status, wantCalls)
			}
		})
	}
}

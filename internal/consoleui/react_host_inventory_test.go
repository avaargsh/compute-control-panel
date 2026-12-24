package consoleui

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func TestReactHostInventoryDelegation(t *testing.T) {
	assets := fstest.MapFS{
		"index.html":        {Data: []byte(`<body data-mode="demo">Demo</body>`)},
		"live.html":         {Data: []byte(`<body data-mode="live">Live</body>`)},
		"assets/main-a.js":  {Data: []byte("export {};")},
		"assets/main-a.css": {Data: []byte("body {}")},
	}
	const origin = "127.0.0.1:8443"
	const path = "/api/v1/console/host-inventory"
	calls := 0
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusUnauthorized)
	})
	if _, err := ReactHandlerWithHostInventory(origin, "demo", assets, api, false); err == nil {
		t.Fatal("demo must not enable host inventory")
	}
	for _, tc := range []struct {
		name, mode, method, path, host string
		enabled, gpu, tls, delegated   bool
		status                         int
	}{
		{"default-live", "live", "GET", path, origin, false, false, true, false, 404},
		{"default-demo", "demo", "GET", path, origin, false, false, false, false, 404},
		{"gpu-only", "live", "GET", path, origin, false, true, true, false, 404},
		{"explicit-live", "live", "GET", path, origin, true, false, true, true, 401},
		{"both-enabled", "live", "GET", path, origin, true, true, true, true, 401},
		{"plain-http", "live", "GET", path, origin, true, false, false, false, 403},
		{"wrong-host", "live", "GET", path, "elsewhere.invalid", true, false, true, false, 403},
		{"encoded-alias", "live", "GET", "/api/v1/console/host-%69nventory", origin, true, false, true, false, 404},
		{"service-route", "live", "GET", "/api/v1/host-inventory", origin, true, false, true, false, 404},
		{"other-api", "live", "GET", "/api/v1/workloads", origin, true, true, true, false, 404},
		{"method-to-authority", "live", "POST", path, origin, true, false, true, true, 401},
		{"query-to-authority", "live", "GET", path + "?pool=other", origin, true, false, true, true, 401},
		{"gpu-disabled", "live", "GET", "/api/v1/gpu-references", origin, true, false, true, false, 404},
		{"gpu-enabled", "live", "GET", "/api/v1/gpu-references", origin, true, true, true, true, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var h http.Handler
			var err error
			if tc.enabled {
				h, err = ReactHandlerWithHostInventory(origin, tc.mode, assets, api, tc.gpu)
			} else if tc.gpu {
				h, err = ReactHandlerWithGPUReferences(origin, tc.mode, assets, api)
			} else {
				h, err = ReactHandler(origin, tc.mode, assets, api)
			}
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(tc.method, tc.path, nil)
			r.Host = tc.host
			if tc.tls {
				r.TLS = &tls.ConnectionState{}
			}
			w := httptest.NewRecorder()
			before := calls
			h.ServeHTTP(w, r)
			want := 0
			if tc.delegated {
				want = 1
			}
			if w.Code != tc.status || calls-before != want {
				t.Fatalf("status=%d calls=%d, want %d/%d", w.Code, calls-before, tc.status, want)
			}
		})
	}
}

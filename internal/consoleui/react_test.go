package consoleui

import (
	"crypto/tls"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func reactTestAssets() fstest.MapFS {
	return fstest.MapFS{
		"index.html":        {Data: []byte(`<body data-mode="demo">Demo</body>`)},
		"live.html":         {Data: []byte(`<body data-mode="live">Live</body>`)},
		"assets/main-a.js":  {Data: []byte("export {};")},
		"assets/main-a.css": {Data: []byte("body {}")},
	}
}

func TestReactHandlerStaticBoundary(t *testing.T) {
	for _, mode := range []string{"demo", "live"} {
		t.Run(mode, func(t *testing.T) {
			api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/observations" && r.URL.Path != "/api/v1/console/session" {
					t.Errorf("unexpected delegated path %s", r.URL.Path)
				}
				w.WriteHeader(http.StatusUnauthorized)
			})
			h, err := ReactHandler("127.0.0.1:8443", mode, reactTestAssets(), api)
			if err != nil {
				t.Fatal(err)
			}
			sessionStatus := http.StatusNotFound
			if mode == "live" {
				sessionStatus = http.StatusUnauthorized
			}
			for _, tc := range []struct {
				name, method, path, host string
				secure                   bool
				status                   int
			}{
				{"entry", "GET", "/", "127.0.0.1:8443", mode == "live", 200},
				{"script", "GET", "/assets/main-a.js", "127.0.0.1:8443", mode == "live", 200},
				{"style", "GET", "/assets/main-a.css", "127.0.0.1:8443", mode == "live", 200},
				{"other entry demo", "GET", "/index.html", "127.0.0.1:8443", mode == "live", 404},
				{"other entry live", "GET", "/live.html", "127.0.0.1:8443", mode == "live", 404},
				{"no directory listing", "GET", "/assets/", "127.0.0.1:8443", mode == "live", 404},
				{"unknown asset", "GET", "/assets/missing.js", "127.0.0.1:8443", mode == "live", 404},
				{"no fallback", "GET", "/other", "127.0.0.1:8443", mode == "live", 404},
				{"query", "GET", "/?project=other", "127.0.0.1:8443", mode == "live", 404},
				{"asset query", "GET", "/assets/main-a.js?x=1", "127.0.0.1:8443", mode == "live", 404},
				{"encoded alias", "GET", "/assets/%6dain-a.js", "127.0.0.1:8443", mode == "live", 404},
				{"static mutation", "POST", "/", "127.0.0.1:8443", mode == "live", 405},
				{"wrong host", "GET", "/", "wrong.example", mode == "live", 403},
				{"observation delegation", "GET", "/api/v1/observations", "127.0.0.1:8443", mode == "live", 401},
				{"session delegation", "GET", "/api/v1/console/session", "127.0.0.1:8443", mode == "live", sessionStatus},
			} {
				t.Run(tc.name, func(t *testing.T) {
					r := httptest.NewRequest(tc.method, tc.path, nil)
					r.Host = tc.host
					if tc.secure {
						r.TLS = &tls.ConnectionState{}
					}
					w := httptest.NewRecorder()
					h.ServeHTTP(w, r)
					if w.Code != tc.status {
						t.Fatalf("status=%d want=%d", w.Code, tc.status)
					}
					if tc.status == 200 {
						if w.Header().Get("Cache-Control") != "no-store" ||
							w.Header().Get("X-Content-Type-Options") != "nosniff" ||
							w.Header().Get("X-Frame-Options") != "DENY" ||
							w.Header().Get("Referrer-Policy") != "no-referrer" ||
							!strings.Contains(w.Header().Get("Content-Security-Policy"), "form-action 'none'") {
							t.Fatalf("missing static response security headers")
						}
						if tc.name == "entry" && !strings.Contains(w.Body.String(), `data-mode="`+mode+`"`) {
							t.Fatal("wrong entry mode")
						}
					}
				})
			}
			if mode == "live" {
				for _, path := range []string{"/", "/api/v1/observations"} {
					r := httptest.NewRequest("GET", path, nil)
					r.Host = "127.0.0.1:8443"
					w := httptest.NewRecorder()
					h.ServeHTTP(w, r)
					if w.Code != 403 {
						t.Fatalf("plain HTTP %s status=%d", path, w.Code)
					}
				}
			}
		})
	}
}

func TestReactHandlerRejectsIncompleteBuild(t *testing.T) {
	api := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	for _, tc := range []struct {
		name, host, mode string
		assets           fs.FS
	}{
		{"invalid mode", "127.0.0.1:8443", "unknown", reactTestAssets()},
		{"nonlocal origin", "example.com:8443", "live", reactTestAssets()},
		{"nil build", "127.0.0.1:8443", "live", nil},
		{"missing entry", "127.0.0.1:8443", "live", fstest.MapFS{}},
		{"wrong entry", "127.0.0.1:8443", "live", fstest.MapFS{"live.html": {Data: []byte(`<body data-mode="demo">`)}}},
		{"missing style", "127.0.0.1:8443", "live", fstest.MapFS{"live.html": {Data: []byte(`<body data-mode="live">`)}, "assets/main-a.js": {Data: []byte("export {};")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ReactHandler(tc.host, tc.mode, tc.assets, api); err == nil {
				t.Fatal("accepted invalid React build")
			}
		})
	}
	assets := reactTestAssets()
	assets["assets/debug.map"] = &fstest.MapFile{Data: []byte("{}")}
	if _, err := ReactHandler("127.0.0.1:8443", "demo", assets, api); err == nil {
		t.Fatal("accepted unapproved build artifact")
	}
}

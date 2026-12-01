package consoleui

import (
	"crypto/tls"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLiveHandlerStaticBoundary(t *testing.T) {
	assets, err := Assets()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Stat(assets, "live.html"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("live entry must not be served by Demo assets")
	}
	api := http.NewServeMux()
	api.HandleFunc("GET /api/v1/observations", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	h, err := LiveHandler("127.0.0.1:8443", api)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, method, path, host string
		secure                   bool
		status                   int
	}{
		{"live page", "GET", "/", "127.0.0.1:8443", true, 200},
		{"shared script", "GET", "/assets/app.js", "127.0.0.1:8443", true, 200},
		{"shared css", "GET", "/assets/styles.css", "127.0.0.1:8443", true, 200},
		{"demo index absent", "GET", "/assets/index.html", "127.0.0.1:8443", true, 404},
		{"unknown route", "GET", "/other", "127.0.0.1:8443", true, 404},
		{"API delegates", "GET", "/api/v1/observations", "127.0.0.1:8443", true, 401},
		{"query rejected", "GET", "/?project=other", "127.0.0.1:8443", true, 404},
		{"mutation rejected", "POST", "/", "127.0.0.1:8443", true, 405},
		{"plain HTTP denied", "GET", "/", "127.0.0.1:8443", false, 403},
		{"wrong host denied", "GET", "/", "other", true, 403},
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
			if tc.status == 200 && w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("static page cached")
			}
			if tc.name == "live page" && (!strings.Contains(w.Body.String(), `data-mode="live"`) ||
				strings.Contains(w.Body.String(), "synthetic/demo") || !strings.Contains(w.Header().Get("Content-Security-Policy"), "form-action 'none'")) {
				t.Fatal("live mode or CSP boundary missing")
			}
		})
	}
}


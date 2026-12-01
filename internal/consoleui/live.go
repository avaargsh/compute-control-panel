package consoleui

import (
	_ "embed"
	"errors"
	"io/fs"
	"net/http"
)

//go:embed live.html
var liveIndex []byte

// LiveHandler adds only the opt-in local browser entry and two shared static
// assets. The existing API remains the sole authority for authentication.
func LiveHandler(originHost string, api http.Handler) (http.Handler, error) {
	if originHost == "" || api == nil {
		return nil, errors.New("live console requires origin and authenticated API")
	}
	assets, err := Assets()
	if err != nil {
		return nil, err
	}
	script, err := fs.ReadFile(assets, "app.js")
	if err != nil {
		return nil, err
	}
	style, err := fs.ReadFile(assets, "styles.css")
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.Host != originHost {
			http.Error(w, "HTTPS origin required", http.StatusForbidden)
			return
		}
		var data []byte
		var contentType string
		switch r.URL.Path {
		case "/":
			data, contentType = liveIndex, "text/html; charset=utf-8"
		case "/assets/app.js":
			data, contentType = script, "text/javascript; charset=utf-8"
		case "/assets/styles.css":
			data, contentType = style, "text/css; charset=utf-8"
		default:
			api.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(data)
	}), nil
}

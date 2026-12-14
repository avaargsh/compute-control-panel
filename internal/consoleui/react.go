package consoleui

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

var reactAssetName = regexp.MustCompile(`^[A-Za-z0-9_-]+\.(js|css)$`)

// ReactHandler composes a built React entry with an existing read-only API on
// the same loopback origin. It neither authenticates nor creates a listener.
// The caller explicitly selects the mode and supplies trusted build assets.
// The legacy packaged UI is selected independently.
func ReactHandler(originHost, mode string, assets fs.FS, api http.Handler) (http.Handler, error) {
	return reactHandler(originHost, mode, assets, api, false, false)
}

// ReactHandlerWithGPUReferences delegates the optional reference route only for
// an explicitly selected Live console. The caller still owns source and auth.
func ReactHandlerWithGPUReferences(originHost, mode string, assets fs.FS, api http.Handler) (http.Handler, error) {
	return reactHandler(originHost, mode, assets, api, true, false)
}

// ReactHandlerWithHostInventory delegates the optional browser endpoint only
// in Live mode. GPU references remain independently selected. The underlying
// API retains all authentication, authorization and evidence validation.
func ReactHandlerWithHostInventory(originHost, mode string, assets fs.FS, api http.Handler, references bool) (http.Handler, error) {
	return reactHandler(originHost, mode, assets, api, references, true)
}

func reactHandler(originHost, mode string, assets fs.FS, api http.Handler, references, hosts bool) (http.Handler, error) {
	if hosts && mode != "live" {
		return nil, errors.New("Host Inventory requires explicit Live React console")
	}
	if references && mode != "live" {
		return nil, errors.New("GPU references require explicit Live React console")
	}
	host, port, err := net.SplitHostPort(originHost)
	n, portErr := strconv.Atoi(port)
	if err != nil || host != "127.0.0.1" || portErr != nil ||
		n < 1 || n > 65535 || strconv.Itoa(n) != port ||
		(mode != "demo" && mode != "live") || assets == nil || api == nil {
		return nil, errors.New("React console requires an explicit loopback origin, mode, build and API")
	}
	entryPath := "index.html"
	if mode == "live" {
		entryPath = "live.html"
	}
	index, err := fs.ReadFile(assets, entryPath)
	if err != nil || !bytes.Contains(index, []byte(`<body data-mode="`+mode+`">`)) {
		return nil, errors.New("React console entry missing or wrong mode")
	}

	// Materialize only approved build files at construction time. No directory
	// listing, arbitrary fs paths, source maps, alternate HTML or SPA fallback.
	type asset struct {
		body        []byte
		contentType string
	}
	routes := map[string]asset{"/": {index, "text/html; charset=utf-8"}}
	entries, err := fs.ReadDir(assets, "assets")
	if err != nil {
		return nil, fmt.Errorf("React console assets unavailable: %w", err)
	}
	var scripts, styles int
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !reactAssetName.MatchString(entry.Name()) {
			return nil, errors.New("React console build contains an unapproved asset")
		}
		path := "assets/" + entry.Name()
		data, err := fs.ReadFile(assets, path)
		if err != nil || len(data) == 0 {
			return nil, errors.New("React console build asset missing or empty")
		}
		if strings.HasSuffix(path, ".js") {
			routes["/"+path] = asset{data, "text/javascript; charset=utf-8"}
			scripts++
		} else {
			routes["/"+path] = asset{data, "text/css; charset=utf-8"}
			styles++
		}
	}
	if scripts == 0 || styles == 0 {
		return nil, errors.New("React console requires built JavaScript and CSS")
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != originHost || (mode == "live" && r.TLS == nil) {
			http.Error(w, "console origin required", http.StatusForbidden)
			return
		}
		if r.URL.RawPath != "" {
			http.NotFound(w, r)
			return
		}
		// Only the existing endpoints consumed by this view are delegated;
		// method, authentication, tenant/project and CSRF checks remain there.
		switch r.URL.Path {
		case "/api/v1/observations":
			api.ServeHTTP(w, r)
			return
		case "/api/v1/console/host-inventory":
			if hosts {
				api.ServeHTTP(w, r)
				return
			}
		case "/api/v1/gpu-references":
			if references {
				api.ServeHTTP(w, r)
				return
			}
		case "/api/v1/console/session", "/api/v1/console/login", "/api/v1/console/logout":
			if mode == "live" {
				api.ServeHTTP(w, r)
				return
			}
		}
		item, found := routes[r.URL.Path]
		if !found || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.NotFound(w, r)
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
		w.Header().Set("Content-Type", item.contentType)
		_, _ = w.Write(item.body)
	}), nil
}

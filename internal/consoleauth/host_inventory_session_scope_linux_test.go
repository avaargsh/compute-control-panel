package consoleauth

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
)

func TestHostInventorySessionScopePublication(t *testing.T) {
	cfg := sessionConfig(t, time.Now)
	binding := pd.InventoryPoolBinding{Scope: pd.Scope{Tenant: cfg.TenantID, Project: cfg.ProjectID, Pool: "pool-a", Model: "model-a", GPU: "gpu-a", Shape: "shape-a", Fabric: "fabric-a"}, ProviderID: "provider-a", ClusterUID: "uid-a"}
	// Exercise the real session boundary with an explicitly mounted fixture.
	// This does not exercise process preflight or production grant authority.
	h, err := newHandlerWithHostInventory(cfg, &testReader{}, nil, func(m *Manager) (http.Handler, error) {
		m.hostInventoryScope = fixedHostInventorySessionScope(binding, "cluster-a")
		return http.NotFoundHandler(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := NewHandler(cfg, &testReader{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name             string
		h                http.Handler
		origin, site     string
		login, wantScope bool
		wantCode         int
	}{
		{"anonymous", h, "", "", false, false, 401},
		{"disabled", plain, "", "", true, false, 200},
		{"enabled", h, cfg.Origin, "same-origin", true, true, 200},
		{"foreign-origin", h, "https://foreign.example.test", "", true, false, 200},
		{"cross-site", h, "", "cross-site", true, false, 200},
		{"same-site", h, "", "same-site", true, false, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := tlsRequest("GET", "/api/v1/console/session?pool_id=foreign", tc.origin, "")
			if tc.site != "" {
				req.Header.Set("Sec-Fetch-Site", tc.site)
			}
			if tc.login {
				login := response(tc.h, tlsRequest("POST", "/api/v1/console/login", cfg.Origin, `{"username":"admin","password":"this-is-a-long-test-password"}`))
				if login.Code != 200 || len(login.Result().Cookies()) != 1 {
					t.Fatal("fixture login failed")
				}
				req.AddCookie(login.Result().Cookies()[0])
			}
			w := response(tc.h, req)
			if w.Code != tc.wantCode || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("unexpected session status %d", w.Code)
			}
			if !tc.wantScope {
				if strings.Contains(w.Body.String(), "host_inventory_scope") {
					t.Fatal("scope leaked")
				}
				return
			}
			var got consoleSessionResponse
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.HostInventoryScope == nil ||
				*got.HostInventoryScope != *fixedHostInventorySessionScope(binding, "cluster-a") {
				t.Fatal("fixed scope unavailable or request changed binding")
			}
		})
	}
}

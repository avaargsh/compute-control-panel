package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWorkloadListRouteComposition(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		enabled            bool
		want               int
	}{
		{"enabled list", "GET", "/api/v1/workloads?limit=1", true, 202},
		{"disabled list", "GET", "/api/v1/workloads", false, 201},
		{"create preserved", "POST", "/api/v1/workloads", true, 201},
		{"detail preserved", "GET", "/api/v1/workloads/id", true, 201},
		{"delete preserved", "DELETE", "/api/v1/workloads/id", true, 201},
		{"head not list", "HEAD", "/api/v1/workloads", true, 201},
		{"trailing slash not list", "GET", "/api/v1/workloads/", true, 201},
		{"encoded alias not list", "GET", "/api/v1/%77orkloads", true, 201},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fallback := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(201) })
			var list http.Handler
			if tc.enabled {
				list = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(202) })
			}
			w := httptest.NewRecorder()
			withWorkloadListRoute(fallback, list).ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.want {
				t.Fatalf("status=%d want=%d", w.Code, tc.want)
			}
		})
	}
}

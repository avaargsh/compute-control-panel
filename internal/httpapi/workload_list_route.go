package httpapi

import "net/http"

// withWorkloadListRoute adds only the canonical collection GET. All other
// requests retain the existing Workload API's dispatch and error behavior.
func withWorkloadListRoute(existing, list http.Handler) http.Handler {
	if list == nil {
		return existing
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v1/workloads" {
			list.ServeHTTP(w, r)
			return
		}
		existing.ServeHTTP(w, r)
	})
}

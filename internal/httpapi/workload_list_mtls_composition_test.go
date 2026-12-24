package httpapi

import (
	"bytes"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWorkloadListMTLSComposition(t *testing.T) {
	o, d, ready, _, _ := p03MTLSFixture(t)
	policy := &listTestPolicy{projects: []string{"project-001"}}
	repo := &listTestRepo{}
	d.List = &WorkloadListDependencies{Authorizer: policy, Repository: repo, CursorKey: bytes.Repeat([]byte{1}, 32)}
	srv, err := NewWorkloadMTLSServer(ready, d, o)
	if err != nil {
		t.Fatal(err)
	}
	if d.List.Authenticator != nil || srv.TLSConfig.MinVersion != tls.VersionTLS13 || srv.TLSConfig.ClientAuth != tls.RequireAndVerifyClientCert {
		t.Fatal("caller mutated or mandatory TLS weakened")
	}
	for _, tc := range []struct {
		ready bool
		want  int
	}{{false, 503}, {true, 401}} {
		ready.Store(tc.ready)
		w := httptest.NewRecorder()
		srv.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/workloads", nil))
		if w.Code != tc.want || repo.calls != 0 || policy.calls != 0 {
			t.Fatalf("status=%d want=%d repo=%d policy=%d", w.Code, tc.want, repo.calls, policy.calls)
		}
	}
	d.List.Authenticator = &listTestAuth{}
	if srv, err := NewWorkloadMTLSServer(ready, d, o); err == nil || srv != nil {
		t.Fatal("accepted externally supplied list authentication")
	}
	d.List.Authenticator = nil
	d.List.CursorKey = nil
	if srv, err := NewWorkloadMTLSServer(ready, d, o); err == nil || srv != nil {
		t.Fatal("accepted missing list key")
	}
	d.List = nil
	srv, err = NewWorkloadMTLSServer(ready, d, o)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	srv.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/workloads", nil))
	if w.Code != http.StatusMethodNotAllowed || !strings.Contains(w.Header().Get("Allow"), "POST") {
		t.Fatalf("disabled list changed collection behavior: %d %s", w.Code, w.Body.String())
	}
}

package kubeinventory

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/observation"
)

func fixtureReader(t *testing.T, handler http.HandlerFunc) (*Reader, string) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	certFile := filepath.Join(t.TempDir(), "kube-ca.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(t.TempDir(), "sa-token")
	if err := os.WriteFile(tokenFile, []byte("node-reader-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC)
	reader, err := NewReader(Config{
		APIServer: server.URL, CAFile: certFile, TokenFile: tokenFile,
		ClusterID: "cluster-a", TenantID: "tenant-a", ProjectID: "project-a",
		ResourceNames:  []string{"nvidia.com/gpu", "huawei.com/Ascend910"},
		ObservationTTL: time.Minute, Timeout: 3 * time.Second,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	// Verify that the TLS authority used by the test is a concrete X.509
	// certificate, not an insecure client transport.
	if _, err := x509.ParseCertificate(server.Certificate().Raw); err != nil {
		t.Fatal(err)
	}
	return reader, tokenFile
}

func TestReadOnlyKubernetesNodesWithGPUResourceQuantities(t *testing.T) {
	calls := 0
	reader, _ := fixtureReader(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/nodes" ||
			r.URL.Query().Get("limit") != "100" ||
			r.Header.Get("Authorization") != "Bearer node-reader-token" {
			t.Errorf("unexpected Kubernetes request: method=%s path=%s query=%q auth=%q", r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("continue") {
		case "":
			_, _ = fmt.Fprint(w, `{"metadata":{"continue":"page-2","resourceVersion":"777"},"items":[{"metadata":{"name":"worker-a","uid":"node-uid-a","resourceVersion":"700"},"status":{"capacity":{"nvidia.com/gpu":"4"},"allocatable":{"nvidia.com/gpu":"3"},"conditions":[{"type":"Ready","status":"True"}]}}]}`)
		case "page-2":
			_, _ = fmt.Fprint(w, `{"metadata":{"continue":"","resourceVersion":"777"},"items":[{"metadata":{"name":"worker-b","uid":"node-uid-b","resourceVersion":"701"},"status":{"capacity":{"huawei.com/Ascend910":"8"},"allocatable":{"huawei.com/Ascend910":"8"},"conditions":[{"type":"Ready","status":"False"}]}}]}`)
		default:
			t.Errorf("unexpected continue token")
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	snapshot, err := reader.ListObservations(context.Background(), "tenant-a", []string{"project-a"})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || snapshot.DataMode != observation.ModeLive || len(snapshot.Items) != 4 {
		t.Fatalf("calls=%d mode=%s items=%+v", calls, snapshot.DataMode, snapshot.Items)
	}
	var nodeHealthy, nodeFailed, nvidiaGPU, ascendGPU bool
	for _, record := range snapshot.Items {
		if record.TenantID != "tenant-a" || record.ProjectID != "project-a" ||
			record.Source == "" || record.SourceRevision == "" || !record.ExpiresAt.After(record.ObservedAt) {
			t.Fatalf("bad provenance/scope: %+v", record)
		}
		view, err := observation.Project(record, record.ObservedAt.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		switch record.Resource.Kind + ":" + record.Resource.Name {
		case "Node:worker-a":
			nodeHealthy = view.Status == observation.StatusAvailable && record.Resource.UID == "node-uid-a"
		case "Node:worker-b":
			nodeFailed = view.Status == observation.StatusUnavailable
		case "NodeGPUResource:worker-a/nvidia.com/gpu":
			nvidiaGPU = record.Quantity != nil && record.Quantity.Capacity == "4" &&
				record.Quantity.Allocatable == "3" && view.Status == observation.StatusUnknown &&
				record.Resource.UID == "" && view.Resource.NodeUID == "node-uid-a" && view.ReasonCode == "NODE_ALLOCATABLE_NOT_FREE_CAPACITY"
		case "NodeGPUResource:worker-b/huawei.com/Ascend910":
			ascendGPU = record.Quantity != nil && record.Quantity.ResourceName == "huawei.com/Ascend910" &&
				record.Quantity.Allocatable == "8" && view.Status == observation.StatusUnknown &&
				view.Resource.NodeUID == "node-uid-b" && view.Resource.UID == ""
		}
	}
	if !(nodeHealthy && nodeFailed && nvidiaGPU && ascendGPU) {
		t.Fatalf("unexpected node/GPU facts: nodeHealthy=%v nodeFailed=%v nvidia=%v ascend=%v", nodeHealthy, nodeFailed, nvidiaGPU, ascendGPU)
	}
}

func TestReaderFiltersByAuthenticatedScopeBeforeCallingKubernetes(t *testing.T) {
	calls := 0
	reader, _ := fixtureReader(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusInternalServerError)
	})
	if _, err := reader.ListObservations(context.Background(), "other-tenant", []string{"project-a"}); !errors.Is(err, ErrScope) {
		t.Fatalf("expected tenant denial, got %v", err)
	}
	got, err := reader.ListObservations(context.Background(), "tenant-a", []string{"other-project"})
	if err != nil || got.DataMode != observation.ModeLive || len(got.Items) != 0 {
		t.Fatalf("ungranted project should not reveal cluster: got=%+v err=%v", got, err)
	}
	if calls != 0 {
		t.Fatalf("Kubernetes API accessed for denied scope: %d", calls)
	}
}

func TestReaderRequiresVerifiedTLSConfiguration(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	temp := t.TempDir()
	caFile := filepath.Join(temp, "valid-ca.pem")
	tokenFile := filepath.Join(temp, "valid-token")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenFile, []byte("test-token"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		mod  func(*Config)
	}{
		{"http forbidden", func(c *Config) { c.APIServer = "http://localhost:6443" }},
		{"userinfo forbidden", func(c *Config) { c.APIServer = "https://user:pass@localhost:6443" }},
		{"query forbidden", func(c *Config) { c.APIServer = "https://localhost:6443/api?x=y" }},
		{"no CA file", func(c *Config) { c.CAFile = "" }},
		{"no token file", func(c *Config) { c.TokenFile = "" }},
		{"no project", func(c *Config) { c.ProjectID = "" }},
		{"no GPU resource", func(c *Config) { c.ResourceNames = nil }},
		{"bad resource name", func(c *Config) { c.ResourceNames = []string{"../secret"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{APIServer: server.URL, CAFile: caFile, TokenFile: tokenFile, ClusterID: "c", TenantID: "t", ProjectID: "p", ResourceNames: []string{"nvidia.com/gpu"}, ObservationTTL: time.Minute}
			tc.mod(&cfg)
			if _, err := NewReader(cfg); err == nil {
				t.Fatal("insecure/invalid config accepted")
			}
		})
	}
}

func TestReaderRejectsMalformedInitialTokenAndRecoversAfterReplacement(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer replacement-token" {
			t.Error("unexpected upstream authorization")
		}
		_, _ = fmt.Fprint(w, `{"metadata":{"resourceVersion":"1"},"items":[]}`)
	}))
	defer server.Close()
	dir := t.TempDir()
	caFile, tokenFile := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "token")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		APIServer: server.URL, CAFile: caFile, TokenFile: tokenFile,
		ClusterID: "c", TenantID: "t", ProjectID: "p", ResourceNames: []string{"nvidia.com/gpu"},
		ObservationTTL: time.Minute,
	}
	writeToken := func(contents string) {
		t.Helper()
		if err := os.WriteFile(tokenFile, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ name, contents string }{
		{"empty", "\n"}, {"embedded space", "fixture-sensitive-value with spaces"},
		{"control byte", "fixture-sensitive-value\x00"}, {"oversized", strings.Repeat("x", maxTokenSize+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeToken(tc.contents)
			_, err := NewReader(cfg)
			if !errors.Is(err, ErrCredentials) || !strings.Contains(err.Error(), "token file") ||
				strings.Contains(err.Error(), "fixture-sensitive-value") || strings.Contains(err.Error(), tokenFile) {
				t.Fatalf("expected a sanitized token file diagnostic, got %v", err)
			}
		})
	}
	writeToken("initial-token\n")
	// Projected credential symlinks are supported, and rotation must be read
	// per request rather than caching the credential validated at startup.
	link := filepath.Join(dir, "projected-token")
	if err := os.Symlink(tokenFile, link); err != nil {
		t.Fatal(err)
	}
	cfg.TokenFile = link
	r, err := NewReader(cfg)
	if err != nil {
		t.Fatal(err)
	}
	writeToken("invalid token")
	if _, err := r.ListObservations(context.Background(), "t", []string{"p"}); !errors.Is(err, ErrCredentials) {
		t.Fatalf("invalid rotated token was not denied: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatal("offline validation or malformed rotation contacted upstream")
	}
	writeToken("replacement-token\n")
	if _, err := r.ListObservations(context.Background(), "t", []string{"p"}); err != nil || calls.Load() != 1 {
		t.Fatalf("valid rotated token did not recover: calls=%d err=%v", calls.Load(), err)
	}
}

func TestKubernetesRBACFailureIsSanitized(t *testing.T) {
	reader, tokenFile := fixtureReader(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, "internal cluster secret: RBAC details")
	})
	_, err := reader.ListObservations(context.Background(), "tenant-a", []string{"project-a"})
	if !errors.Is(err, ErrForbidden) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("403 not categorized/sanitized: %v", err)
	}
	if err := os.WriteFile(tokenFile, []byte("\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = reader.ListObservations(context.Background(), "tenant-a", []string{"project-a"})
	if !errors.Is(err, ErrCredentials) {
		t.Fatalf("empty or rotated-away token not denied: %v", err)
	}
}

func TestPaginationRepetitionFailsClosed(t *testing.T) {
	reader, _ := fixtureReader(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"metadata":{"continue":"repeat-me","resourceVersion":"1"},"items":[]}`)
	})
	_, err := reader.ListObservations(context.Background(), "tenant-a", []string{"project-a"})
	if !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("repeated continuation should fail: %v", err)
	}
}

// A transport failure on a later page must not turn the earlier page into
// an inventory result, or be misreported as malformed source data.
func TestNodeBodyReadFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{"truncated", ErrUnavailable},
		{"timeout", ErrUnavailable},
		{"malformed", ErrInvalidResponse},
		{"oversized", ErrInvalidResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var recovered atomic.Bool
			bodyFlushed := make(chan struct{})
			releaseBody := make(chan struct{})
			reader, _ := fixtureReader(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Query().Get("continue") == "" {
					_, _ = fmt.Fprint(w, `{"metadata":{"continue":"page-2","resourceVersion":"777"},"items":[{"metadata":{"name":"worker-a","uid":"node-uid-a","resourceVersion":"700"}}]}`)
					return
				}
				if r.URL.Query().Get("continue") != "page-2" {
					t.Error("unexpected continuation")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if recovered.Load() {
					_, _ = fmt.Fprint(w, `{"metadata":{"resourceVersion":"777"},"items":[{"metadata":{"name":"worker-b","uid":"node-uid-b","resourceVersion":"701"}}]}`)
					return
				}
				switch tc.name {
				case "truncated":
					w.Header().Set("Content-Length", "128")
					_, _ = fmt.Fprint(w, "PRIVATE_UPSTREAM_MARKER")
				case "timeout":
					// Keep the HTTP body incomplete until the client read
					// returns. Returning on r.Context cancellation races the
					// client's timer with a valid final chunk (malformed JSON,
					// rather than an interrupted transfer).
					_, _ = fmt.Fprint(w, "PRIVATE_UPSTREAM_MARKER")
					if err := http.NewResponseController(w).Flush(); err != nil {
						t.Errorf("flush partial response: %v", err)
					}
					close(bodyFlushed)
					<-releaseBody
				case "malformed":
					_, _ = fmt.Fprint(w, "PRIVATE_UPSTREAM_MARKER")
				case "oversized":
					_, _ = fmt.Fprint(w, strings.Repeat("x", maxResponseSize+1))
				}
			})
			// Release before fixtureReader's server.Close cleanup, even if
			// an assertion fails. No handler waits on client cancellation.
			t.Cleanup(func() { close(releaseBody) })
			if tc.name == "timeout" {
				reader.client.Timeout = time.Second
			}
			got, err := reader.ListObservations(context.Background(), "tenant-a", []string{"project-a"})
			if tc.name == "timeout" {
				select {
				case <-bodyFlushed:
				default:
					t.Fatal("timeout occurred before the partial HTTP response was flushed")
				}
			}
			if !errors.Is(err, tc.want) || len(got.Items) != 0 || got.DataMode != "" || strings.Contains(err.Error(), "PRIVATE_UPSTREAM_MARKER") {
				t.Fatalf("expected redacted %v and no partial inventory: mode=%q items=%d err=%v", tc.want, got.DataMode, len(got.Items), err)
			}
			recovered.Store(true)
			got, err = reader.ListObservations(context.Background(), "tenant-a", []string{"project-a"})
			if err != nil || got.DataMode != observation.ModeLive || len(got.Items) != 2 {
				t.Fatalf("recovered source: mode=%q items=%d err=%v", got.DataMode, len(got.Items), err)
			}
		})
	}
}

func TestInvalidNodeUIDOrGPUQuantityFailsClosed(t *testing.T) {
	for _, payload := range []string{
		`{"metadata":{"resourceVersion":"1"},"items":[{"metadata":{"name":"a","resourceVersion":"1"}}]}`,
		`{"metadata":{"resourceVersion":"1"},"items":[{"metadata":{"name":"a","uid":"u1","resourceVersion":"1"},"status":{"capacity":{"nvidia.com/gpu":"not-a-number"},"allocatable":{"nvidia.com/gpu":"1"}}}]}`,
		`{"metadata":{"resourceVersion":"1"},"items":[{"metadata":{"name":"a","uid":"u1","resourceVersion":"1"},"status":{"capacity":{"nvidia.com/gpu":"1"},"allocatable":{"nvidia.com/gpu":"2"}}}]}`,
	} {
		reader, _ := fixtureReader(t, func(w http.ResponseWriter, r *http.Request) { _, _ = fmt.Fprint(w, payload) })
		_, err := reader.ListObservations(context.Background(), "tenant-a", []string{"project-a"})
		if !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("malformed input accepted: payload=%s err=%v", payload, err)
		}
	}
}

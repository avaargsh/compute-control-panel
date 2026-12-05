package facility

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// Opt-in real PromQL engine rehearsal using an operator-provided local
// Prometheus binary. No external endpoint, image pull or physical meter.
// Ordinary CI exercises the HTTP contract and real candidate PostgreSQL.
func TestPrometheusReaderRealEngine(t *testing.T) {
	binary := os.Getenv("CCP_PROMETHEUS_TEST_BIN")
	if binary == "" {
		t.Skip("requires local Prometheus binary")
	}
	source := "meter-local"
	domain := Domain{ID: "local-cooling", Kind: Cooling}
	observed := time.Now().UTC().Add(-time.Second).Truncate(time.Millisecond)
	var phase atomic.Int32
	var lastScraped atomic.Int32
	exporter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		p := phase.Load()
		at := observed
		if p == 2 {
			at = observed.Add(-3 * time.Minute)
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		for i, value := range []string{"40000", "5000", "0", prometheusSeconds(at), "2"} {
			if p == 1 && i == 1 {
				continue // target remains up but a required series disappears
			}
			_, _ = fmt.Fprintf(w, "%s{source_id=%q,domain_id=%q,kind=%q} %s\n",
				prometheusMetrics[i], source, domain.ID, domain.Kind, value)
		}
		lastScraped.Store(p)
	}))
	defer exporter.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "prometheus.yml")
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf("global:\n  scrape_interval: 200ms\n  scrape_timeout: 100ms\nscrape_configs:\n  - job_name: facility\n    static_configs:\n      - targets: [%q]\n", exporter.Listener.Addr().String())), 0600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "engine.log")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--config.file="+cfg, "--storage.tsdb.path="+filepath.Join(dir, "data"), "--web.listen-address="+addr)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			data, _ := os.ReadFile(logPath)
			t.Logf("Prometheus log:\n%s", data)
		}
	}()
	reader, err := NewPrometheusReader("http://"+addr, source, domain)
	if err != nil {
		t.Fatal(err)
	}
	poll := func(check func() bool) {
		t.Helper()
		for !check() {
			select {
			case <-ctx.Done():
				t.Fatal("Prometheus rehearsal did not converge:", ctx.Err())
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	var valid TelemetrySample
	var readErr error
	poll(func() bool {
		valid, readErr = reader.Read(ctx)
		return readErr == nil
	})
	if valid.Kind != Cooling || valid.Revision != 2 || valid.OperationalWatts != 40000 ||
		*valid.UnmanagedWatts != 5000 || !valid.ObservedAt.Equal(observed) {
		t.Fatalf("unexpected real PromQL sample: %+v", valid)
	}
	for _, p := range []int32{1, 0, 2} {
		phase.Store(p)
		poll(func() bool { return lastScraped.Load() == p })
		poll(func() bool {
			s, err := reader.Read(ctx)
			if p == 0 {
				return err == nil && s.ObservedAt.Equal(observed)
			}
			return errors.Is(err, ErrInvalidTelemetry) && s == (TelemetrySample{})
		})
	}
	t.Log("facility_prometheus_engine=PASS prometheus=real exporter=synthetic missing_series=denied stale_observation=denied production=false")
}

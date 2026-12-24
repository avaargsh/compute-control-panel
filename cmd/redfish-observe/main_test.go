package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
	"github.com/avaargsh/compute-control-panel/internal/observation"
)

func TestVersionFlag(t *testing.T) {
	want := buildinfo.Line("redfish-observe") + "\n"
	for _, args := range [][]string{{"-version"}, {"--version"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var out bytes.Buffer
			if err := run(context.Background(), args, &out); err != nil || out.String() != want {
				t.Fatalf("err=%v output=%q", err, out.String())
			}
		})
	}
}

func TestVersionFlagRejectsExtraArguments(t *testing.T) {
	for _, args := range [][]string{
		{"-version", "extra"},
		{"--version", "extra"},
		{"-chassis", "c1", "-version"},
		{"-version", "-chassis", "c1"},
		{"--version", "-endpoint", "https://bmc.example"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var out bytes.Buffer
			err := run(context.Background(), args, &out)
			if err == nil || out.Len() != 0 || !strings.Contains(err.Error(), "-version must be used alone") {
				t.Fatalf("err=%v output=%q", err, out.String())
			}
		})
	}
}

func TestRunReadOnly(t *testing.T) {
	const resource = "/redfish/v1/Chassis/C1/EnvironmentMetrics"
	var requests atomic.Int32
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		u, p, ok := r.BasicAuth()
		if r.Method != http.MethodGet || r.URL.Path != resource || !ok || u != "observer" || p != "fixture-secret" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"@odata.id":"`+resource+`","@odata.type":"#EnvironmentMetrics.v1_5_0.EnvironmentMetrics","PowerWatts":{"Reading":650.25}}`)
	}))
	defer s.Close()
	dir := t.TempDir()
	ca, password := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "password")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(password, []byte("fixture-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-endpoint", s.URL, "-chassis", "C1", "-source", "rack-bmc", "-ca", ca, "-username", "observer", "-password-file", password}
	var out bytes.Buffer
	if err := run(context.Background(), args, &out); err != nil {
		t.Fatal(err)
	}
	var snapshot observation.RedfishSnapshot
	if err := json.Unmarshal(out.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.SourceID != "rack-bmc" || snapshot.PowerWatts == nil || snapshot.PowerWatts.Value != 650.25 || snapshot.TemperatureCelsius != nil || bytes.Contains(out.Bytes(), []byte("fixture-secret")) {
		t.Fatalf("unexpected result: %+v", snapshot)
	}
	out.Reset()
	if err := run(context.Background(), args[:len(args)-2], &out); err == nil || out.Len() != 0 {
		t.Fatal("accepted missing credential file")
	}
	if err := run(context.Background(), append(args, "unexpected"), &out); err == nil || out.Len() != 0 {
		t.Fatal("accepted invalid args")
	}
	if err := run(context.Background(), append(args, "-format", "prometheus"), &out); err == nil || out.Len() != 0 {
		t.Fatal("unexpected chassis prometheus format")
	}
	if requests.Load() != 1 {
		t.Fatalf("unexpected BMC requests: %d", requests.Load())
	}
}

func TestRunCDUReadOnly(t *testing.T) {
	const resource = "/redfish/v1/ThermalEquipment/CDUs/1"
	var requests atomic.Int32
	var fail atomic.Bool
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if fail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		u, p, ok := r.BasicAuth()
		if r.Method != "GET" || r.URL.Path != resource || !ok || u != "observer" || p != "fixture-secret" {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"@odata.id":"`+resource+`","@odata.type":"#CoolingUnit.v1_5_0.CoolingUnit","Id":"1","EquipmentType":"CDU","Status":{"Health":"Critical"}}`)
	}))
	defer s.Close()
	dir := t.TempDir()
	ca, password := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "password")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(password, []byte("fixture-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-endpoint", s.URL, "-cdu", "1", "-source", "lab-cdu", "-ca", ca, "-username", "observer", "-password-file", password}
	var out bytes.Buffer
	if err := run(context.Background(), args, &out); err != nil {
		t.Fatal(err)
	}
	var got observation.CDUSnapshot
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.CDUID != "1" || got.Health != "Critical" || got.Primary != nil || got.Secondary != nil || got.LeakDetection != nil || len(got.Resources) != 1 || bytes.Contains(out.Bytes(), []byte("fixture-secret")) {
		t.Fatalf("unexpected CDU observation %+v", got)
	}
	out.Reset()
	if err := run(context.Background(), append(args, "-chassis", "1"), &out); err == nil || out.Len() != 0 || requests.Load() != 1 {
		t.Fatal("ambiguous flags contacted source")
	}
	out.Reset()
	if err := run(context.Background(), append(args, "-format", "prometheus"), &out); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out.Bytes(), []byte(`ccp_cdu_health_info{cdu_id="1",source_id="lab-cdu",state="critical"} 1`)) ||
		!bytes.Contains(out.Bytes(), []byte(`ccp_cdu_connector_group_present{cdu_id="1",side="primary",source_id="lab-cdu"} 0`)) ||
		bytes.Contains(out.Bytes(), []byte("fixture-secret")) || bytes.Contains(out.Bytes(), []byte("ccp_cdu_modeled_heat_watts")) {
		t.Fatalf("unexpected metrics: %s", out.Bytes())
	}
	out.Reset()
	if err := run(context.Background(), append(args, "-format", "unknown"), &out); err == nil || out.Len() != 0 || requests.Load() != 2 {
		t.Fatal("unsupported format contacted source")
	}
	fail.Store(true)
	if err := run(context.Background(), append(args, "-format", "prometheus"), &out); err == nil || out.Len() != 0 || requests.Load() != 3 {
		t.Fatal("failed source emitted a partial successful frame")
	}
}

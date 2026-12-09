package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/capacity/rawbenchmark"
)

func TestScanCLI(t *testing.T) {
	dir := t.TempDir()
	manifest := scanManifest{Version: "ccp/slo-scan-manifest/v1", Limits: rawbenchmark.SLOLimits{MinSuccessfulSamples: 1, MinSuccessRate: 1, MaxP95TTFTms: 400, MaxP95TPOTms: 700, MaxP95E2Ems: 1800, MinOutputTokensPerSecond: 1}}
	for i, n := range []uint64{1, 2, 4} {
		id := fmt.Sprintf("r%d", i)
		first := 200
		if i == 1 {
			first = 900
		}
		raw := fmt.Sprintf(`{"run_id":%q,"request_id":"a","scenario":"s","model_revision":"m","success":true,"input_tokens":100,"output_tokens":3,"start_ms":0,"end_ms":1000,"first_content_token_ms":%d}`, id, first)
		name := id + ".jsonl"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		manifest.Points = append(manifest.Points, scanManifestPoint{NominalConcurrency: n, Raw: name, Expected: rawbenchmark.Expectation{SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(raw))), RunID: id, Scenario: "s", ModelRevision: "m"}})
	}
	path := filepath.Join(dir, "manifest.json")
	original, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		mutate func([]byte) []byte
	}{
		{"valid", func(b []byte) []byte { return b }},
		{"wrong digest", func(b []byte) []byte {
			return bytes.Replace(b, []byte(manifest.Points[1].Expected.SHA256), []byte(strings.Repeat("0", 64)), 1)
		}},
		{"unknown field", func(b []byte) []byte { return append([]byte(`{"extra":1,`), b[1:]...) }},
		{"duplicate field", func(b []byte) []byte { return append([]byte(`{"VERSION":"ccp/slo-scan-manifest/v1",`), b[1:]...) }},
		{"trailing", func(b []byte) []byte { return append(append([]byte{}, b...), []byte(`{}`)...) }},
		{"unsupported version", func(b []byte) []byte { return bytes.Replace(b, []byte("ccp/slo-scan-manifest/v1"), []byte("other"), 1) }},
		{"missing artifact", func(b []byte) []byte { return bytes.Replace(b, []byte("r1.jsonl"), []byte("missing.jsonl"), 1) }},
		{"directory artifact", func(b []byte) []byte { return bytes.Replace(b, []byte("r1.jsonl"), []byte("."), 1) }},
		{"mixed revision", func(b []byte) []byte {
			return bytes.Replace(b, []byte(`"ModelRevision":"m"`), []byte(`"ModelRevision":"other"`), 1)
		}},
		{"oversize artifact", func(b []byte) []byte { return bytes.Replace(b, []byte("r1.jsonl"), []byte("oversize.jsonl"), 1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "oversize artifact" {
				f, err := os.Create(filepath.Join(dir, "oversize.jsonl"))
				if err != nil {
					t.Fatal(err)
				}
				if err := f.Truncate(16<<20 + 1); err != nil {
					t.Fatal(err)
				}
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(path, tc.mutate(original), 0600); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err := run([]string{"scan", "-manifest", path}, &out, &bytes.Buffer{})
			if tc.name != "valid" {
				if err == nil || out.Len() != 0 {
					t.Fatalf("invalid scan accepted: %v, %s", err, out.String())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got rawbenchmark.SLOScanResult
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Version != "ccp/slo-scan/v1" || got.EvidenceStatus != "UNATTESTED" || got.MaxPassingPrefixConcurrency != 1 || len(got.Points) != 3 || got.Points[0].Status != rawbenchmark.ScanPass || got.Points[1].Status != rawbenchmark.ScanMiss || got.Points[2].Status != rawbenchmark.ScanPass {
				t.Fatalf("unexpected scan: %+v", got)
			}
		})
	}
}

func TestScanCLIArguments(t *testing.T) {
	var out, diagnostic bytes.Buffer
	if err := run([]string{"scan", "-help"}, &out, &diagnostic); err != nil || out.Len() != 0 || !strings.Contains(diagnostic.String(), "-manifest") {
		t.Fatalf("help: %v %q %q", err, out.String(), diagnostic.String())
	}
	for _, args := range [][]string{{"scan"}, {"scan", "-manifest", "missing", "extra"}, {"scan", "-unknown"}} {
		if err := run(args, &out, &diagnostic); err == nil || out.Len() != 0 {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestScanManifestLimits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "manifest.json")
	for _, tc := range []struct {
		name string
		make func() []byte
	}{
		{"too many points", func() []byte {
			raw, err := json.Marshal(scanManifest{Version: "ccp/slo-scan-manifest/v1", Points: make([]scanManifestPoint, rawbenchmark.MaxScanPoints+1)})
			if err != nil {
				t.Fatal(err)
			}
			return raw
		}},
		{"oversize manifest", func() []byte { return bytes.Repeat([]byte(" "), scanManifestMaxBytes+1) }},
		{"invalid UTF8", func() []byte { return []byte{0xff} }},
		{"empty points", func() []byte { return []byte(`{"version":"ccp/slo-scan-manifest/v1","points":[]}`) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, tc.make(), 0600); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			if err := run([]string{"scan", "-manifest", path}, &out, &bytes.Buffer{}); err == nil || out.Len() != 0 {
				t.Fatalf("accepted: %v %s", err, out.String())
			}
		})
	}
}

func TestScanFileReadBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "raw.jsonl")
	if err := os.WriteFile(path, []byte("1234"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := readScanFile(path, 4); err != nil || string(got) != "1234" {
		t.Fatalf("exact limit: %q %v", got, err)
	}
	if got, err := readScanFile(path, 3); err == nil || got != nil {
		t.Fatalf("accepted over budget: %q %v", got, err)
	}
}

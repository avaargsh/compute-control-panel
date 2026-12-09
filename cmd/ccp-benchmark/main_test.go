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
)

const sample = `{"run_id":"r","request_id":"a","scenario":"s","model_revision":"m","success":true,"input_tokens":100,"output_tokens":3,"start_ms":0,"end_ms":1000,"first_content_token_ms":200}`

func TestRunReport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "raw.jsonl")
	if err := os.WriteFile(path, []byte(sample), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-raw", path, "-sha256", fmt.Sprintf("%x", sha256.Sum256([]byte(sample))), "-run", "r", "-scenario", "s", "-model-revision", "m"}
	var out bytes.Buffer
	if err := run(args, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var got outputReport
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.EvidenceStatus != "UNATTESTED" || got.Expectation.RunID != "r" || got.Report.P95E2Ems != 1000 || got.Report.SuccessRate != 1 || got.Report.ITLAvailable {
		t.Fatalf("report: %+v", got)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != sample {
		t.Fatalf("raw modified: %v", err)
	}
	for name, changed := range map[string][]string{
		"missing":      args[:len(args)-2],
		"wrong digest": append(append([]string{}, args[:2]...), append([]string{"-sha256", strings.Repeat("0", 64)}, args[4:]...)...),
		"extra":        append(append([]string{}, args...), "extra"),
		"bad file":     append([]string{"-raw", path + ".missing"}, args[2:]...),
	} {
		t.Run(name, func(t *testing.T) {
			out.Reset()
			if err := run(changed, &out, &bytes.Buffer{}); err == nil || out.Len() != 0 {
				t.Fatalf("accepted: %v %s", err, out.String())
			}
		})
	}
	out.Reset()
	var help bytes.Buffer
	if err := run([]string{"-help"}, &out, &help); err != nil || out.Len() != 0 || !strings.Contains(help.String(), "-raw") {
		t.Fatalf("help: %v %q %q", err, out.String(), help.String())
	}
}

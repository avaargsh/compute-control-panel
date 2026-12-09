package rawbenchmark

import (
	"io"
	"strings"
	"testing"
)

func TestReportPreservesSummaryAndReportsSuccessfulE2E(t *testing.T) {
	failed := `{"run_id":"r","request_id":"c","scenario":"s","model_revision":"m","success":false,"input_tokens":100,"output_tokens":1,"start_ms":1000,"end_ms":4000}`
	raw := first + "\n" + second + "\n" + failed
	got, err := VerifyReport([]byte(raw), pin(raw))
	want, legacyErr := Verify([]byte(raw), pin(raw))
	if err != nil || legacyErr != nil || got.Summary != want || got.Summary.Attempts != 3 || got.Summary.Successes != 2 || got.Summary.WallSeconds != 4 || got.Summary.InputTokensPerSecond != 50 || got.Summary.OutputTokensPerSecond != 1.5 || got.SuccessRate != 2.0/3 || got.SuccessfulRequestsPerSecond != 0.5 || got.P95E2Ems != 1800 || got.E2ESamples != 2 || got.ITLAvailable {
		t.Fatalf("report: %+v, legacy: %+v, errors: %v %v", got, want, err, legacyErr)
	}
}

func TestReportRejectsInvalidArtifacts(t *testing.T) {
	for name, raw := range map[string]string{
		"duplicate":              first + "\n" + first,
		"no successful attempts": `{"run_id":"r","request_id":"c","scenario":"s","model_revision":"m","success":false,"input_tokens":100,"output_tokens":0,"start_ms":0,"end_ms":1000}`,
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := VerifyReport([]byte(raw), pin(raw)); err == nil || got != (Report{}) {
				t.Fatalf("accepted: %+v, %v", got, err)
			}
		})
	}
	if got, err := VerifyReport([]byte(first), pin(second)); err == nil || got != (Report{}) {
		t.Fatalf("accepted wrong digest: %+v, %v", got, err)
	}
}

func TestReportReaderBounds(t *testing.T) {
	got, err := VerifyReportReader(strings.NewReader(first), pin(first))
	if err != nil || got.E2ESamples != 1 {
		t.Fatalf("reader: %+v %v", got, err)
	}
	for _, r := range []io.Reader{nil, strings.NewReader(strings.Repeat(" ", maxArtifactBytes+1))} {
		if got, err := VerifyReportReader(r, pin(first)); err == nil || got != (Report{}) {
			t.Fatalf("invalid reader accepted: %+v %v", got, err)
		}
	}
}

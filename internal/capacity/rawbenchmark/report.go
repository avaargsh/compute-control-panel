package rawbenchmark

import "io"

// Report adds descriptive metrics to the unchanged v1 Summary. Successful
// request latency excludes failed attempts; the rate denominators include all
// attempts (success rate) and the entire run wall time (request throughput).
// V1 records do not include individual token timestamps: ITLAvailable is always
// false, and TPOT must not be presented as the inter-token latency distribution.
// The report does not attest the source, runtime, hardware or deployment.
type Report struct {
	Summary                     Summary
	SuccessRate                 float64
	SuccessfulRequestsPerSecond float64
	P95E2Ems                    float64
	E2ESamples                  int64
	ITLAvailable                bool
}

// VerifyReport shares the v1 validation and recomputation path with Verify.
// It is descriptive only and does not change signed benchmark claim encoding.
// An invalid artifact or one without a successful attempt returns no report.
func VerifyReport(raw []byte, expected Expectation) (Report, error) {
	var report Report
	if _, err := verify(raw, expected, &report); err != nil {
		return Report{}, err
	}
	return report, nil
}

// VerifyReportReader bounds reads before passing the exact bytes to VerifyReport.
// The expected digest must be obtained independently of the reader.
func VerifyReportReader(r io.Reader, expected Expectation) (Report, error) {
	if r == nil {
		return Report{}, ErrInvalid
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxArtifactBytes+1))
	if err != nil || len(raw) > maxArtifactBytes {
		return Report{}, ErrInvalid
	}
	return VerifyReport(raw, expected)
}

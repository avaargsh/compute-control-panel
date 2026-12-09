package rawbenchmark

const maxScanPoints = 64
const maxScanBytes = 64 << 20

// Scan input limits are shared with file-based callers before allocating raw artifacts.
const (
	MaxScanPoints        = maxScanPoints
	MaxScanBytes         = maxScanBytes
	MaxScanArtifactBytes = maxArtifactBytes
)

const (
	ScanPass                = "PASS"
	ScanMiss                = "SLO_MISS"
	ScanInsufficientSamples = "INSUFFICIENT_SAMPLES"
)

// ScanPoint carries a caller-declared concurrency level and independently
// pinned artifact. V1 does not authenticate the actual offered concurrency.
type ScanPoint struct {
	NominalConcurrency uint64
	Expected           Expectation
	Raw                []byte
}

type SLOLimits struct {
	MinSuccessfulSamples                                                              int64
	MinSuccessRate, MaxP95TTFTms, MaxP95TPOTms, MaxP95E2Ems, MinOutputTokensPerSecond float64
}

type ScanPointResult struct {
	NominalConcurrency uint64
	Expected           Expectation
	Status             string
	Report             Report
}

type SLOScanResult struct {
	Version, EvidenceStatus     string
	Limits                      SLOLimits
	Points                      []ScanPointResult
	MaxPassingPrefixConcurrency uint64
}

// VerifySLOScan recomputes each run using the existing V1 verifier. It compares
// only supplied, strictly increasing nominal levels of one scenario and model
// revision. The prefix stops at the first miss or insufficient sample count.
// No interpolation, deployment equivalence, or capacity authorization is
// implied. An invalid artifact (including an all-failed V1 run) invalidates
// the entire scan rather than silently omitting a level.
func VerifySLOScan(points []ScanPoint, limits SLOLimits) (SLOScanResult, error) {
	fail := func() (SLOScanResult, error) { return SLOScanResult{}, ErrInvalid }
	if len(points) == 0 || len(points) > maxScanPoints || limits.MinSuccessfulSamples <= 0 || limits.MinSuccessfulSamples > maxRows || limits.MinSuccessRate > 1 {
		return fail()
	}
	for _, v := range []float64{limits.MinSuccessRate, limits.MaxP95TTFTms, limits.MaxP95TPOTms, limits.MaxP95E2Ems, limits.MinOutputTokensPerSecond} {
		if !finite(v) || v <= 0 {
			return fail()
		}
	}
	base := points[0].Expected
	out := SLOScanResult{Version: "ccp/slo-scan/v1", EvidenceStatus: "UNATTESTED", Limits: limits}
	seen := make(map[string]bool, len(points))
	var last uint64
	remaining := maxScanBytes
	prefix := true
	for _, point := range points {
		expected := point.Expected
		if point.NominalConcurrency <= last || expected.ModelRevision != base.ModelRevision || expected.Scenario != base.Scenario || seen[expected.RunID] || len(point.Raw) > remaining {
			return fail()
		}
		remaining -= len(point.Raw)
		last = point.NominalConcurrency
		seen[expected.RunID] = true
		report, err := VerifyReport(point.Raw, expected)
		if err != nil {
			return fail()
		}
		status := ScanPass
		switch {
		case report.Summary.Successes < limits.MinSuccessfulSamples:
			status = ScanInsufficientSamples
		case report.SuccessRate < limits.MinSuccessRate || report.Summary.P95TTFTms > limits.MaxP95TTFTms || report.Summary.P95TPOTms > limits.MaxP95TPOTms || report.P95E2Ems > limits.MaxP95E2Ems || report.Summary.OutputTokensPerSecond < limits.MinOutputTokensPerSecond:
			status = ScanMiss
		}
		out.Points = append(out.Points, ScanPointResult{NominalConcurrency: point.NominalConcurrency, Expected: expected, Status: status, Report: report})
		prefix = prefix && status == ScanPass
		if prefix {
			out.MaxPassingPrefixConcurrency = point.NominalConcurrency
		}
	}
	return out, nil
}

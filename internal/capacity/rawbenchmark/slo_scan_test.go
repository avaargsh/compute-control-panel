package rawbenchmark

import (
	"math"
	"strings"
	"testing"
)

func scanPoint(n uint64, run, raw string) ScanPoint {
	raw = strings.ReplaceAll(raw, `"run_id":"r"`, `"run_id":"`+run+`"`)
	expected := pin(raw)
	expected.RunID = run
	return ScanPoint{NominalConcurrency: n, Expected: expected, Raw: []byte(raw)}
}

func scanLimits() SLOLimits {
	return SLOLimits{MinSuccessfulSamples: 1, MinSuccessRate: 1, MaxP95TTFTms: 400, MaxP95TPOTms: 700, MaxP95E2Ems: 1800, MinOutputTokensPerSecond: 1}
}

func TestScanStopsPassingPrefixAtFirstMiss(t *testing.T) {
	slow := strings.Replace(first, `"first_content_token_ms":200`, `"first_content_token_ms":900`, 1)
	points := []ScanPoint{scanPoint(1, "a", first), scanPoint(2, "b", first+"\n"+second), scanPoint(4, "c", slow), scanPoint(8, "d", first)}
	got, err := VerifySLOScan(points, scanLimits())
	if err != nil || got.EvidenceStatus != "UNATTESTED" || got.MaxPassingPrefixConcurrency != 2 || len(got.Points) != 4 || got.Points[0].Status != ScanPass || got.Points[1].Status != ScanPass || got.Points[2].Status != ScanMiss || got.Points[3].Status != ScanPass || got.Points[1].Report.P95E2Ems != 1800 || got.Points[1].Report.Summary.OutputTokensPerSecond != 3 {
		t.Fatalf("scan: %+v, %v", got, err)
	}
}

func TestScanInsufficientSamplesAndNoPassingPrefix(t *testing.T) {
	limits := scanLimits()
	limits.MinSuccessfulSamples = 2
	got, err := VerifySLOScan([]ScanPoint{scanPoint(1, "a", first), scanPoint(2, "b", first+"\n"+second)}, limits)
	if err != nil || got.MaxPassingPrefixConcurrency != 0 || got.Points[0].Status != ScanInsufficientSamples || got.Points[1].Status != ScanPass {
		t.Fatalf("scan: %+v, %v", got, err)
	}
}

func TestScanRejectsInvalidInput(t *testing.T) {
	for name, mutate := range map[string]func([]ScanPoint, *SLOLimits) []ScanPoint{
		"empty": func(p []ScanPoint, l *SLOLimits) []ScanPoint { return nil },
		"duplicate level": func(p []ScanPoint, l *SLOLimits) []ScanPoint {
			p[1].NominalConcurrency = p[0].NominalConcurrency
			return p
		},
		"unordered":      func(p []ScanPoint, l *SLOLimits) []ScanPoint { p[0], p[1] = p[1], p[0]; return p },
		"zero level":     func(p []ScanPoint, l *SLOLimits) []ScanPoint { p[0].NominalConcurrency = 0; return p },
		"duplicate run":  func(p []ScanPoint, l *SLOLimits) []ScanPoint { p[1] = p[0]; p[1].NominalConcurrency = 2; return p },
		"mixed model":    func(p []ScanPoint, l *SLOLimits) []ScanPoint { p[1].Expected.ModelRevision = "other"; return p },
		"mixed scenario": func(p []ScanPoint, l *SLOLimits) []ScanPoint { p[1].Expected.Scenario = "other"; return p },
		"wrong digest": func(p []ScanPoint, l *SLOLimits) []ScanPoint {
			p[1].Expected.SHA256 = strings.Repeat("0", 64)
			return p
		},
		"nan limit":            func(p []ScanPoint, l *SLOLimits) []ScanPoint { l.MaxP95E2Ems = math.NaN(); return p },
		"zero samples":         func(p []ScanPoint, l *SLOLimits) []ScanPoint { l.MinSuccessfulSamples = 0; return p },
		"invalid success rate": func(p []ScanPoint, l *SLOLimits) []ScanPoint { l.MinSuccessRate = 1.1; return p },
		"infinite throughput":  func(p []ScanPoint, l *SLOLimits) []ScanPoint { l.MinOutputTokensPerSecond = math.Inf(1); return p },
		"too many points":      func(p []ScanPoint, l *SLOLimits) []ScanPoint { return make([]ScanPoint, maxScanPoints+1) },
		"all failed": func(p []ScanPoint, l *SLOLimits) []ScanPoint {
			p[1] = scanPoint(2, "b", strings.Replace(first, `"success":true`, `"success":false`, 1))
			return p
		},
	} {
		t.Run(name, func(t *testing.T) {
			limits := scanLimits()
			p := mutate([]ScanPoint{scanPoint(1, "a", first), scanPoint(2, "b", second)}, &limits)
			if got, err := VerifySLOScan(p, limits); err == nil || got.Points != nil || got.MaxPassingPrefixConcurrency != 0 || got.EvidenceStatus != "" {
				t.Fatalf("accepted: %+v, %v", got, err)
			}
		})
	}
}

func TestScanEachSLOThreshold(t *testing.T) {
	failed := strings.ReplaceAll(strings.Replace(first, `"success":true`, `"success":false`, 1), `"request_id":"a"`, `"request_id":"b"`)
	for name, mutate := range map[string]func(*SLOLimits){
		"success rate": func(l *SLOLimits) { l.MinSuccessRate = 0.75 },
		"ttft":         func(l *SLOLimits) { l.MaxP95TTFTms = 199 },
		"tpot":         func(l *SLOLimits) { l.MaxP95TPOTms = 399 },
		"e2e":          func(l *SLOLimits) { l.MaxP95E2Ems = 999 },
		"goodput":      func(l *SLOLimits) { l.MinOutputTokensPerSecond = 3.01 },
	} {
		t.Run(name, func(t *testing.T) {
			limits := scanLimits()
			limits.MinSuccessRate = 0.5
			mutate(&limits)
			got, err := VerifySLOScan([]ScanPoint{scanPoint(1, "a", first+"\n"+failed)}, limits)
			if err != nil || got.MaxPassingPrefixConcurrency != 0 || got.Points[0].Status != ScanMiss {
				t.Fatalf("scan: %+v, %v", got, err)
			}
		})
	}
}

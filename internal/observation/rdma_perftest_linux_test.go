package observation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

func perftestArtifact(t *testing.T, src, dst RDMACorrelationEndpoint, w RDMAMeasurementWindow) ([]byte, PerftestWriteBWExpectation) {
	t.Helper()
	_, run := benchmarkArtifact(t, src, dst, w)
	run.Tool, run.ToolVersion = "ib_write_bw", "fixture-1"
	line := strings.Repeat("-", 87)
	// Synthetic fixture in the upstream native output format, not lab data.
	raw := []byte(line + "\n #bytes     #iterations    BW peak[Gb/sec]    BW average[Gb/sec]   MsgRate[Mpps]\n 65536      5000       0.00           52.50         0.100136\n" + line + "\n")
	sum := sha256.Sum256(raw)
	run.SHA256 = hex.EncodeToString(sum[:])
	return raw, PerftestWriteBWExpectation{
		Run: run, Profile: "rc-single-qp-iterations-host-memory-no-peak",
		BothEndpointsCompleted: true, MessageBytes: 65536, Iterations: 5000, BandwidthUnit: "Gb/sec",
	}
}

func TestCrossNodePerftestWriteBW(t *testing.T) {
	src, dst, w, _, read := crossNodeRDMAFixture(t)
	raw, expected := perftestArtifact(t, src, dst, w)
	for _, unit := range []string{"Gb/sec", "MiB/sec"} {
		t.Run(unit, func(t *testing.T) {
			e := expected
			e.BandwidthUnit = unit
			b := []byte(strings.ReplaceAll(string(raw), "Gb/sec", unit))
			if unit == "MiB/sec" {
				b = []byte(strings.ReplaceAll(string(b), "52.50", "6258.49"))
			}
			sum := sha256.Sum256(b)
			e.Run.SHA256 = hex.EncodeToString(sum[:])
			got, err := ReadCrossNodePerftestWriteBW(context.Background(), b, e, src, dst, read)
			if err != nil {
				t.Fatal(err)
			}
			if got.Schema != "ccp.network.perftest-write-bw.v1" || got.RunID != e.Run.RunID || got.ToolVersion != e.Run.ToolVersion ||
				got.ArtifactSHA256 != e.Run.SHA256 || string(got.RawReport) != string(b) || got.ReportedMessageBytes != 65536 ||
				got.ReportedIterations != 5000 || got.DerivedPayloadBytes != 327680000 || got.BandwidthUnit != unit ||
				got.ReportedAverage <= 0 || got.ReportedMessageRateMpps != 0.100136 || got.Network.MeasurementWindow != w ||
				got.Profile != e.Profile {
				t.Fatalf("wrong perftest evidence: %+v", got)
			}
			want := got.ReportedAverage * 1e9 / 8
			if unit == "MiB/sec" {
				want = got.ReportedAverage * (1 << 20)
			}
			if got.ReportedAverageBytesPerSecond != want {
				t.Fatalf("unit conversion: %v != %v", got.ReportedAverageBytesPerSecond, want)
			}
			b[0] = 'x'
			if got.RawReport[0] != '-' {
				t.Fatal("raw report aliases caller")
			}
		})
	}
}

func TestCrossNodePerftestRejectsInvalidReports(t *testing.T) {
	src, dst, w, _, _ := crossNodeRDMAFixture(t)
	raw, expected := perftestArtifact(t, src, dst, w)
	neverRead := func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		t.Fatal("invalid report reached liveness reader")
		return hostidentity.HostLivenessReceipt{}, nil
	}
	for _, tc := range []string{"digest", "profile", "incomplete", "wrong tool", "empty version", "foreign endpoint", "wrong unit", "legacy MB", "size mismatch", "count mismatch", "multiple rows", "no footer", "preamble", "trailing bytes", "extra column", "nan", "infinity", "negative", "nonzero peak", "zero average", "inconsistent rate", "bad integer", "overflow", "oversized", "bad control", "negative uncertainty"} {
		t.Run(tc, func(t *testing.T) {
			b, e := string(raw), expected
			switch tc {
			case "digest":
				e.Run.SHA256 = strings.Repeat("0", 64)
			case "profile":
				e.Profile = "duplex"
			case "incomplete":
				e.BothEndpointsCompleted = false
			case "wrong tool":
				e.Run.Tool = "ib_read_bw"
			case "empty version":
				e.Run.ToolVersion = ""
			case "foreign endpoint":
				e.Run.Destination.Scope.NodeUID = "foreign"
			case "wrong unit":
				e.BandwidthUnit = "MiB/sec"
			case "legacy MB":
				b = strings.ReplaceAll(b, "Gb/sec", "MB/sec")
				e.BandwidthUnit = "MB/sec"
			case "size mismatch":
				e.MessageBytes++
			case "count mismatch":
				e.Iterations++
			case "multiple rows":
				b = strings.Replace(b, "0.100136\n", "0.100136\n 65536 5000 0.00 52.50 0.100136\n", 1)
			case "no footer":
				b = strings.Join(strings.Split(b, "\n")[:3], "\n") + "\n"
			case "preamble":
				b = "RDMA_Write BW Test\n" + b
			case "trailing bytes":
				b += "failure\n"
			case "extra column":
				b = strings.Replace(b, "0.100136\n", "0.100136 4.0\n", 1)
			case "nan":
				b = strings.Replace(b, "52.50", "NaN", 1)
			case "infinity":
				b = strings.Replace(b, "52.50", "Inf", 1)
			case "negative":
				b = strings.Replace(b, "52.50", "-1.00", 1)
			case "nonzero peak":
				b = strings.Replace(b, "0.00", "1.00", 1)
			case "zero average":
				b = strings.Replace(b, "52.50", "0.00", 1)
			case "inconsistent rate":
				b = strings.Replace(b, "0.100136", "0.200136", 1)
			case "bad integer":
				b = strings.Replace(b, "65536", "065536", 1)
			case "overflow":
				b = strings.Replace(b, "65536", "18446744073709551615", 1)
				e.MessageBytes = ^uint64(0)
			case "oversized":
				b = strings.Repeat("x", 4097)
			case "bad control":
				b = strings.Replace(b, "52.50", "52.50\x00", 1)
			case "negative uncertainty":
				e.Run.ClockUncertainty = -time.Nanosecond
			}
			if tc != "digest" {
				sum := sha256.Sum256([]byte(b))
				e.Run.SHA256 = hex.EncodeToString(sum[:])
			}
			got, err := ReadCrossNodePerftestWriteBW(context.Background(), []byte(b), e, src, dst, neverRead)
			if err == nil || !reflect.DeepEqual(got, CrossNodePerftestWriteBWEvidence{}) {
				t.Fatalf("accepted %s: %+v %v", tc, got, err)
			}
		})
	}
}

func TestCrossNodePerftestRejectsUncoveredMeasurement(t *testing.T) {
	src, dst, w, _, read := crossNodeRDMAFixture(t)
	w.StartedAt = w.StartedAt.Add(-time.Second)
	raw, expected := perftestArtifact(t, src, dst, w)
	got, err := ReadCrossNodePerftestWriteBW(context.Background(), raw, expected, src, dst, read)
	if err == nil || !reflect.DeepEqual(got, CrossNodePerftestWriteBWEvidence{}) {
		t.Fatalf("accepted uncovered window: %+v %v", got, err)
	}
}

func TestExtractPerftestWriteBWReport(t *testing.T) {
	// Setup output intentionally contains placeholder connection metadata.
	// The extraction must retain only byte-exact numeric report bytes.
	sep := strings.Repeat("-", 87)
	block := sep + "\n #bytes #iterations BW peak[Gb/sec] BW average[Gb/sec] MsgRate[Mpps]\n 65536 5000 0.00 52.50 0.100136\t \n" + sep + "\n"
	preamble := "RDMA_Write BW Test\nDevice: mlx5_0\nlocal address: placeholder\nremote address: placeholder\n"
	stdout := []byte(preamble + block)
	got, err := ExtractPerftestWriteBWReport(stdout)
	if err != nil || string(got) != block {
		t.Fatalf("extract: %q %v", got, err)
	}
	stdout[len(preamble)] = '!'
	if got[0] != '-' {
		t.Fatal("extracted bytes alias stdout")
	}
	for _, tc := range []string{preamble + block + block, preamble + block + "unexpected\n", preamble, strings.Repeat("x", 65537) + block, strings.Replace(block, "Gb/sec", "MB/sec", 2), strings.TrimSuffix(block, "\n")} {
		if got, err := ExtractPerftestWriteBWReport([]byte(tc)); err == nil || got != nil {
			t.Fatalf("accepted invalid stdout: %q", got)
		}
	}
}

func TestPerftestReportPrecision(t *testing.T) {
	sep := strings.Repeat("-", 87)
	raw := []byte(sep + "\n #bytes #iterations BW peak[Gb/sec] BW average[Gb/sec] MsgRate[Mpps]\n 2 5000 0.000000 0.073090 4.568125\n" + sep + "\n")
	e := PerftestWriteBWExpectation{MessageBytes: 2, Iterations: 5000, BandwidthUnit: "Gb/sec"}
	avg, rate, converted, ok := parsePerftestWriteBW(raw, e)
	if !ok || avg != 0.073090 || rate != 4.568125 || converted != avg*125000000 {
		t.Fatalf("six-decimal upstream format: %v %v %v %v", avg, rate, converted, ok)
	}
}

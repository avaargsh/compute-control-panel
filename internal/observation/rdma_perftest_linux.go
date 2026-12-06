package observation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// PerftestWriteBWProfile describes the one supported externally attested
// client/server invocation: finite iterations, one RC QP, one direction,
// one size, host memory, and -N (no peak calculation).
const PerftestWriteBWProfile = "rc-single-qp-iterations-host-memory-no-peak"

// PerftestWriteBWExpectation must be supplied by an independently trusted
// run manifest. The native report table does not identify its producer,
// endpoints, invocation, exit statuses or measurement clock.
type PerftestWriteBWExpectation struct {
	Run                    RDMABenchmarkExpectation
	Profile                string
	BothEndpointsCompleted bool
	MessageBytes           uint64
	Iterations             uint64
	BandwidthUnit          string
}

// CrossNodePerftestWriteBWEvidence retains tool-reported aggregate metrics
// and independent network coverage. DerivedPayloadBytes is only the product
// of the two reported counts; it is not observed wire traffic. The bandwidth
// conversion preserves the tool's time basis, not the manifest wall interval.
type CrossNodePerftestWriteBWEvidence struct {
	Schema                        string                `json:"schema"`
	RunID                         string                `json:"run_id"`
	ToolVersion                   string                `json:"tool_version"`
	Profile                       string                `json:"profile"`
	ArtifactSHA256                string                `json:"artifact_sha256"`
	RawReport                     []byte                `json:"raw_report"`
	ReportedMessageBytes          uint64                `json:"reported_message_bytes,string"`
	ReportedIterations            uint64                `json:"reported_iterations,string"`
	DerivedPayloadBytes           uint64                `json:"derived_payload_bytes,string"`
	BandwidthUnit                 string                `json:"bandwidth_unit"`
	ReportedAverage               float64               `json:"reported_average"`
	ReportedAverageBytesPerSecond float64               `json:"reported_average_bytes_per_second"`
	ReportedMessageRateMpps       float64               `json:"reported_message_rate_mpps"`
	Network                       CrossNodeRDMAEvidence `json:"network"`
}

const (
	maxPerftestReportBytes = 4096
	maxPerftestStdoutBytes = 64 << 10
	perftestSeparator      = "---------------------------------------------------------------------------------------"
)

// ExtractPerftestWriteBWReport selects the byte-exact terminal report block
// from complete bounded stdout; setup addresses and remote keys are not
// included in the returned artifact. It does not verify successful exit,
// invocation, producer or numeric values. The caller must retain and check
// independent provenance and use ReadCrossNodePerftestWriteBW for validation.
func ExtractPerftestWriteBWReport(stdout []byte) ([]byte, error) {
	fail := func() ([]byte, error) { return nil, errors.New("invalid perftest terminal report block") }
	if len(stdout) == 0 || len(stdout) > maxPerftestStdoutBytes || bytes.Count(stdout, []byte("#bytes")) != 1 {
		return fail()
	}
	lines := bytes.Split(stdout, []byte{'\n'})
	if len(lines) < 5 {
		return fail()
	}
	last := lines[len(lines)-5:]
	header := strings.Join(strings.Fields(string(last[1])), " ")
	if string(last[0]) != perftestSeparator || string(last[3]) != perftestSeparator || len(last[4]) != 0 ||
		(header != perftestReportHeader("Gb/sec") && header != perftestReportHeader("MiB/sec")) ||
		len(strings.Fields(string(last[2]))) != 5 {
		return fail()
	}
	report := bytes.Join(last, []byte{'\n'})
	if len(report) > maxPerftestReportBytes {
		return fail()
	}
	return report, nil
}

func perftestReportHeader(unit string) string {
	return "#bytes #iterations BW peak[" + unit + "] BW average[" + unit + "] MsgRate[Mpps]"
}

// ReadCrossNodePerftestWriteBW consumes the terminal native client report
// block (separator, header, one data row, separator, all LF-terminated).
// Never synthesize E2 serial records from this aggregate report. A trusted
// runner must extract the byte-exact block and authenticate all manifest
// expectations, including both successful exits and the supported profile.
// This function never executes tools or attests hardware or data integrity.
func ReadCrossNodePerftestWriteBW(ctx context.Context, raw []byte, expected PerftestWriteBWExpectation,
	source, destination RDMACorrelationEndpoint,
	readLiveness func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error),
) (CrossNodePerftestWriteBWEvidence, error) {
	fail := func() (CrossNodePerftestWriteBWEvidence, error) {
		return CrossNodePerftestWriteBWEvidence{}, errors.New("unproven perftest RDMA write bandwidth report")
	}
	run := expected.Run
	wall := run.Window.FinishedAt.Sub(run.Window.StartedAt)
	if ctx == nil || ctx.Err() != nil || readLiveness == nil || len(raw) == 0 || len(raw) > maxPerftestReportBytes ||
		run.Tool != "ib_write_bw" || !networkName.MatchString(run.RunID) || !networkName.MatchString(run.ToolVersion) ||
		expected.Profile != PerftestWriteBWProfile || !expected.BothEndpointsCompleted ||
		!matchesRDMABenchmarkPort(run.Source, source) || !matchesRDMABenchmarkPort(run.Destination, destination) ||
		run.Window.StartedAt.IsZero() || wall <= 0 || wall > 30*time.Second || run.ClockUncertainty < 0 ||
		expected.MessageBytes == 0 || expected.MessageBytes > 1<<23 || expected.Iterations < 100 || expected.Iterations > 1<<32 ||
		expected.MessageBytes > math.MaxUint64/expected.Iterations {
		return fail()
	}
	raw = bytes.Clone(raw)
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != run.SHA256 {
		return fail()
	}
	average, rate, bytesPerSecond, ok := parsePerftestWriteBW(raw, expected)
	if !ok {
		return fail()
	}
	network, err := ReadCrossNodeRDMAEvidence(ctx, source, destination, run.Window, run.ClockUncertainty, readLiveness)
	now := time.Now().UTC()
	if err != nil || ctx.Err() != nil || now.Before(network.CheckedAt) || !now.Before(network.ValidUntil) {
		return fail()
	}
	return CrossNodePerftestWriteBWEvidence{
		Schema: "ccp.network.perftest-write-bw.v1", RunID: run.RunID, ToolVersion: run.ToolVersion,
		Profile: expected.Profile, ArtifactSHA256: run.SHA256, RawReport: raw,
		ReportedMessageBytes: expected.MessageBytes, ReportedIterations: expected.Iterations,
		DerivedPayloadBytes: expected.MessageBytes * expected.Iterations, BandwidthUnit: expected.BandwidthUnit,
		ReportedAverage: average, ReportedAverageBytesPerSecond: bytesPerSecond, ReportedMessageRateMpps: rate,
		Network: network,
	}, nil
}

// The native table uses explicit decimal Gb/sec or binary MiB/sec. Legacy
// MB/sec is deliberately unsupported because its unit is ambiguous.
func parsePerftestWriteBW(raw []byte, expected PerftestWriteBWExpectation) (float64, float64, float64, bool) {
	var factor float64
	switch expected.BandwidthUnit {
	case "Gb/sec":
		factor = 125000000
	case "MiB/sec":
		factor = 1 << 20
	default:
		return 0, 0, 0, false
	}
	for _, b := range raw {
		if b != '\n' && b != '\t' && (b < 32 || b > 126) {
			return 0, 0, 0, false
		}
	}
	lines := strings.Split(string(raw), "\n")
	if len(lines) != 5 || lines[0] != perftestSeparator || lines[3] != perftestSeparator || lines[4] != "" {
		return 0, 0, 0, false
	}
	header := perftestReportHeader(expected.BandwidthUnit)
	fields := strings.Fields(lines[2])
	if strings.Join(strings.Fields(lines[1]), " ") != header || len(fields) != 5 ||
		fields[0] != strconv.FormatUint(expected.MessageBytes, 10) || fields[1] != strconv.FormatUint(expected.Iterations, 10) {
		return 0, 0, 0, false
	}
	peak, peakPrecision, peakOK := perftestDecimal(fields[2])
	average, precision, avgOK := perftestDecimal(fields[3])
	rate, ratePrecision, rateOK := perftestDecimal(fields[4])
	if !peakOK || !avgOK || !rateOK || peak != 0 || average <= 0 ||
		peakPrecision != precision || (precision != 2 && precision != 6) || ratePrecision != 6 {
		return 0, 0, 0, false
	}
	// Both columns are calculated from the same tool timing in this profile.
	// Account for the printed decimal rounding in each column, not an
	// arbitrary bandwidth threshold or external wall-clock denominator.
	rateInBandwidthUnit := rate * 1e6 * float64(expected.MessageBytes) / factor
	tolerance := 0.5*math.Pow10(-precision) + 0.5*float64(expected.MessageBytes)/factor
	if math.Abs(average-rateInBandwidthUnit) > tolerance+math.Abs(rateInBandwidthUnit)*1e-12 {
		return 0, 0, 0, false
	}
	return average, rate, average * factor, true
}

func perftestDecimal(s string) (float64, int, bool) {
	whole, fraction, ok := strings.Cut(s, ".")
	if !ok || len(whole) == 0 || len(whole) > 19 || len(fraction) == 0 || len(fraction) > 6 {
		return 0, 0, false
	}
	for _, part := range []string{whole, fraction} {
		for _, c := range part {
			if c < '0' || c > '9' {
				return 0, 0, false
			}
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	return v, len(fraction), err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
}

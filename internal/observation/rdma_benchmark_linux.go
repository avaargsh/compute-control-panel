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

// RDMABenchmarkPort identifies one independently provisioned endpoint.
type RDMABenchmarkPort struct {
	Scope    hostidentity.ObservationScope
	HCA      string
	Port     uint32
	NodeGUID string
}

// RDMABenchmarkExpectation must come from an independently authenticated
// run manifest (including artifact hash, producer version and endpoints).
// It is not an authorization credential or proof that the benchmark ran.
type RDMABenchmarkExpectation struct {
	RunID, SHA256, Tool, ToolVersion string
	Source, Destination              RDMABenchmarkPort
	Window                           RDMAMeasurementWindow
	ClockUncertainty                 time.Duration
}

// CrossNodeRDMABenchmarkEvidence retains a checked normalized artifact and
// independent network observation coverage. Payload rate is computed only
// from completed serial transfer records, never from port counters.
type CrossNodeRDMABenchmarkEvidence struct {
	Schema                string                `json:"schema"`
	RunID                 string                `json:"run_id"`
	Tool                  string                `json:"tool"`
	ToolVersion           string                `json:"tool_version"`
	ArtifactSHA256        string                `json:"artifact_sha256"`
	RawArtifact           []byte                `json:"raw_artifact"`
	CompletedTransfers    int                   `json:"completed_transfers"`
	PayloadBytes          uint64                `json:"payload_bytes,string"`
	WallNanoseconds       int64                 `json:"wall_nanoseconds"`
	PayloadBytesPerSecond float64               `json:"payload_bytes_per_second"`
	Network               CrossNodeRDMAEvidence `json:"network"`
}

const (
	maxRDMABenchmarkArtifactBytes = 1 << 20
	maxRDMABenchmarkTransfers     = 4096
	rdmaBenchmarkHeader           = "run_id,sequence,started_at,finished_at,payload_bytes,status"
)

// ReadCrossNodeRDMABenchmark verifies a bounded normalized serial
// point-to-point transfer artifact, independently recomputes payload rate,
// then requires fresh P0-E1 coverage. It does not execute a benchmark,
// attest the producer, or attribute aggregate port increments to a run.
func ReadCrossNodeRDMABenchmark(ctx context.Context, raw []byte, expected RDMABenchmarkExpectation,
	source, destination RDMACorrelationEndpoint,
	readLiveness func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error),
) (CrossNodeRDMABenchmarkEvidence, error) {
	fail := func() (CrossNodeRDMABenchmarkEvidence, error) {
		return CrossNodeRDMABenchmarkEvidence{}, errors.New("unproven cross-node RDMA benchmark artifact")
	}
	wall := expected.Window.FinishedAt.Sub(expected.Window.StartedAt)
	if ctx == nil || ctx.Err() != nil || readLiveness == nil ||
		len(raw) == 0 || len(raw) > maxRDMABenchmarkArtifactBytes ||
		!networkName.MatchString(expected.RunID) || !networkName.MatchString(expected.Tool) || !networkName.MatchString(expected.ToolVersion) ||
		!matchesRDMABenchmarkPort(expected.Source, source) || !matchesRDMABenchmarkPort(expected.Destination, destination) ||
		expected.Window.StartedAt.IsZero() || wall <= 0 || wall > 30*time.Second || expected.ClockUncertainty < 0 {
		return fail()
	}
	raw = bytes.Clone(raw)
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != expected.SHA256 {
		return fail()
	}
	count, total, ok := verifyRDMABenchmarkTransfers(ctx, raw, expected)
	if !ok {
		return fail()
	}
	network, err := ReadCrossNodeRDMAEvidence(ctx, source, destination, expected.Window, expected.ClockUncertainty, readLiveness)
	if err != nil || ctx.Err() != nil || !time.Now().UTC().Before(network.ValidUntil) {
		return fail()
	}
	return CrossNodeRDMABenchmarkEvidence{
		Schema: "ccp.network.rdma-benchmark.v1", RunID: expected.RunID,
		Tool: expected.Tool, ToolVersion: expected.ToolVersion, ArtifactSHA256: expected.SHA256, RawArtifact: raw,
		CompletedTransfers: count, PayloadBytes: total, WallNanoseconds: int64(wall),
		PayloadBytesPerSecond: float64(total) / wall.Seconds(), Network: network,
	}, nil
}

func matchesRDMABenchmarkPort(expected RDMABenchmarkPort, actual RDMACorrelationEndpoint) bool {
	return expected.Scope == actual.Scope && expected.HCA == actual.HCA &&
		expected.Port == actual.Port && expected.NodeGUID == actual.NodeGUID
}

// Only the fixed unquoted, LF-terminated CSV dialect is accepted. Every
// successful record is one completed, nonoverlapping payload transfer in
// the selected direction. Gaps count in the wall-clock denominator.
func verifyRDMABenchmarkTransfers(ctx context.Context, raw []byte, expected RDMABenchmarkExpectation) (int, uint64, bool) {
	header, rest, ok := bytes.Cut(raw, []byte{'\n'})
	if !ok || string(header) != rdmaBenchmarkHeader {
		return 0, 0, false
	}
	var count int
	var total uint64
	last := expected.Window.StartedAt
	for len(rest) > 0 {
		if ctx.Err() != nil || count >= maxRDMABenchmarkTransfers {
			return 0, 0, false
		}
		var line []byte
		line, rest, ok = bytes.Cut(rest, []byte{'\n'})
		if !ok || len(line) > 512 {
			return 0, 0, false
		}
		fields := strings.Split(string(line), ",")
		if len(fields) != 6 || fields[0] != expected.RunID || fields[1] != strconv.Itoa(count+1) || fields[5] != "completed" {
			return 0, 0, false
		}
		start, startErr := time.Parse(time.RFC3339Nano, fields[2])
		finish, finishErr := time.Parse(time.RFC3339Nano, fields[3])
		payload, payloadErr := strconv.ParseUint(fields[4], 10, 64)
		if startErr != nil || finishErr != nil || start.UTC().Format(time.RFC3339Nano) != fields[2] ||
			finish.UTC().Format(time.RFC3339Nano) != fields[3] || start.Before(last) || !start.Before(finish) ||
			finish.After(expected.Window.FinishedAt) || (count == 0 && !start.Equal(last)) ||
			payloadErr != nil || payload == 0 || strconv.FormatUint(payload, 10) != fields[4] || total > math.MaxUint64-payload {
			return 0, 0, false
		}
		count++
		total += payload
		last = finish
	}
	return count, total, count > 0 && last.Equal(expected.Window.FinishedAt)
}

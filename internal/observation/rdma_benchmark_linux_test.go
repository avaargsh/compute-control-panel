package observation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

func benchmarkArtifact(t *testing.T, src, dst RDMACorrelationEndpoint, w RDMAMeasurementWindow) ([]byte, RDMABenchmarkExpectation) {
	t.Helper()
	mid := w.StartedAt.Add(w.FinishedAt.Sub(w.StartedAt) / 2)
	row := func(seq int, start, finish time.Time, payload uint64) string {
		return fmt.Sprintf("run-1,%d,%s,%s,%d,completed\n", seq, start.UTC().Format(time.RFC3339Nano), finish.UTC().Format(time.RFC3339Nano), payload)
	}
	raw := []byte("run_id,sequence,started_at,finished_at,payload_bytes,status\n" + row(1, w.StartedAt, mid, 1024) + row(2, mid, w.FinishedAt, 2048))
	sum := sha256.Sum256(raw)
	return raw, RDMABenchmarkExpectation{
		RunID: "run-1", SHA256: hex.EncodeToString(sum[:]), Tool: "normalized-test", ToolVersion: "1.0",
		Source:      RDMABenchmarkPort{Scope: src.Scope, HCA: src.HCA, Port: src.Port, NodeGUID: src.NodeGUID},
		Destination: RDMABenchmarkPort{Scope: dst.Scope, HCA: dst.HCA, Port: dst.Port, NodeGUID: dst.NodeGUID},
		Window:      w, ClockUncertainty: 5 * time.Millisecond,
	}
}

func TestCrossNodeRDMABenchmarkEvidence(t *testing.T) {
	src, dst, w, _, read := crossNodeRDMAFixture(t)
	raw, expected := benchmarkArtifact(t, src, dst, w)
	count, total, ok := verifyRDMABenchmarkTransfers(context.Background(), raw, expected)
	if !ok || count != 2 || total != 3072 {
		t.Fatalf("raw verification failed: %d %d %t %q", count, total, ok, raw)
	}
	got, err := ReadCrossNodeRDMABenchmark(context.Background(), raw, expected, src, dst, read)
	if err != nil {
		t.Fatal(err)
	}
	if got.Schema != "ccp.network.rdma-benchmark.v1" || got.RunID != expected.RunID || got.ArtifactSHA256 != expected.SHA256 ||
		got.CompletedTransfers != 2 || got.PayloadBytes != 3072 || got.WallNanoseconds != int64(w.FinishedAt.Sub(w.StartedAt)) ||
		math.Abs(got.PayloadBytesPerSecond-3072/w.FinishedAt.Sub(w.StartedAt).Seconds()) > 1e-9 ||
		got.Network.MeasurementWindow != w || got.Tool != expected.Tool || got.ToolVersion != expected.ToolVersion ||
		string(got.RawArtifact) != string(raw) {
		t.Fatalf("incorrect recomputed result: %+v", got)
	}
	raw[0] = '!'
	if got.RawArtifact[0] != 'r' {
		t.Fatal("artifact alias")
	}
}

func TestCrossNodeRDMABenchmarkRejectsMalformedOrForeignEvidence(t *testing.T) {
	src, dst, w, _, _ := crossNodeRDMAFixture(t)
	raw, expected := benchmarkArtifact(t, src, dst, w)
	neverRead := func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		t.Fatal("invalid artifact reached reader")
		return hostidentity.HostLivenessReceipt{}, nil
	}
	for _, name := range []string{"digest", "foreign run", "foreign scope", "foreign port", "empty version", "bad header", "duplicate sequence", "zero bytes", "noncanonical bytes", "failed transfer", "overflow", "overlap", "missing last transfer", "extra field", "oversized", "empty", "negative uncertainty"} {
		t.Run(name, func(t *testing.T) {
			b, e := string(raw), expected
			switch name {
			case "digest":
				e.SHA256 = strings.Repeat("0", 64)
			case "foreign run":
				e.RunID = "other"
			case "foreign scope":
				e.Destination.Scope.NodeUID = "other"
			case "foreign port":
				e.Source.Port = 2
			case "empty version":
				e.ToolVersion = ""
			case "bad header":
				b = strings.Replace(b, "payload_bytes", "bytes", 1)
			case "duplicate sequence":
				b = strings.Replace(b, "run-1,2,", "run-1,1,", 1)
			case "zero bytes":
				b = strings.Replace(b, ",1024,", ",0,", 1)
			case "noncanonical bytes":
				b = strings.Replace(b, ",1024,", ",01024,", 1)
			case "failed transfer":
				b = strings.Replace(b, ",completed", ",failed", 1)
			case "overflow":
				b = strings.Replace(b, ",1024,", ",18446744073709551615,", 1)
			case "overlap":
				mid := w.StartedAt.Add(w.FinishedAt.Sub(w.StartedAt) / 2)
				b = strings.ReplaceAll(b, "run-1,2,"+mid.UTC().Format(time.RFC3339Nano), "run-1,2,"+w.StartedAt.UTC().Format(time.RFC3339Nano))
			case "missing last transfer":
				b = strings.Join(strings.Split(b, "\n")[:2], "\n") + "\n"
			case "extra field":
				b = strings.Replace(b, ",completed\n", ",completed,unknown\n", 1)
			case "oversized":
				b = strings.Repeat("x", 1<<20+1)
			case "empty":
				b = ""
			case "negative uncertainty":
				e.ClockUncertainty = -time.Nanosecond
			}
			if name != "digest" {
				sum := sha256.Sum256([]byte(b))
				e.SHA256 = hex.EncodeToString(sum[:])
			}
			got, err := ReadCrossNodeRDMABenchmark(context.Background(), []byte(b), e, src, dst, neverRead)
			if err == nil || !reflect.DeepEqual(got, CrossNodeRDMABenchmarkEvidence{}) {
				t.Fatalf("accepted %s: %+v %v", name, got, err)
			}
		})
	}
}

func TestCrossNodeRDMABenchmarkRejectsUncoveredWindow(t *testing.T) {
	src, dst, w, _, read := crossNodeRDMAFixture(t)
	w.StartedAt = w.StartedAt.Add(-time.Second)
	raw, expected := benchmarkArtifact(t, src, dst, w)
	got, err := ReadCrossNodeRDMABenchmark(context.Background(), raw, expected, src, dst, read)
	if err == nil || !reflect.DeepEqual(got, CrossNodeRDMABenchmarkEvidence{}) {
		t.Fatalf("uncovered measurement: %+v %v", got, err)
	}
}

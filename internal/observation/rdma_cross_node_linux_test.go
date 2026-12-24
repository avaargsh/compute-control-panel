package observation

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

func crossNodeRDMAFixture(t *testing.T) (RDMACorrelationEndpoint, RDMACorrelationEndpoint, RDMAMeasurementWindow, time.Time, func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error)) {
	t.Helper()
	routes := [2]HostNetworkRoute{hostRDMAFixture(t), hostRDMAFixture(t)}
	routes[1].Scope.HostID, routes[1].Scope.NodeUID = "host-b", "node-b"
	// Both nodes intentionally have the same local HCA name, port and GUID.
	// Only the separately provisioned scope identifies a node.
	if err := os.WriteFile(filepath.Join(routes[1].SysfsRoot, "class/infiniband/mlx5_0/ports/1/counters/port_rcv_data"), []byte("101\n"), 0600); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Add(-time.Second)
	read := func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		live, err := hostidentity.ObserveHostLiveness(ctx, scope, func(context.Context) (hostidentity.HeartbeatObservation, error) {
			return hostidentity.HeartbeatObservation{Scope: scope, Epoch: 1, Sequence: 7, ObservedAt: time.Now().UTC(), LastRecordedAt: base, Freshness: hostidentity.HeartbeatFreshness{State: hostidentity.HeartbeatFresh, ExpiresAt: base.Add(time.Minute)}}, nil
		}, func(context.Context) (hostidentity.NodeLeaseEvidence, error) {
			return hostidentity.NodeLeaseEvidence{Scope: scope, ObservedAt: time.Now().UTC(), ExpiresAt: base.Add(time.Minute), NodeResourceVersion: "node-rv", LeaseUID: "lease-uid", LeaseResourceVersion: "lease-rv", Fresh: true}, nil
		}, 5*time.Second)
		if err != nil {
			return hostidentity.HostLivenessReceipt{}, err
		}
		r, ok := live.Receipt()
		if !ok {
			return hostidentity.HostLivenessReceipt{}, errors.New("invalid fixture receipt")
		}
		return r, nil
	}
	var endpoints [2]RDMACorrelationEndpoint
	var errs [2]error
	var wg sync.WaitGroup
	for i := range routes {
		wg.Go(func() {
			evidence, err := ObserveHostRDMADiagnosticEvidence(context.Background(), routes[i], read, 400*time.Millisecond, 10*time.Second)
			errs[i] = err
			endpoints[i] = RDMACorrelationEndpoint{
				Scope: routes[i].Scope, HCA: "mlx5_0", Port: 1, NodeGUID: "0123:4567:89ab:cdef", Evidence: evidence,
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var before, after [2]time.Time
	for i, ep := range endpoints {
		var report HostRDMADiagnosticReport
		if err := json.Unmarshal(ep.Evidence.report, &report); err != nil {
			t.Fatal(err)
		}
		p := report.Observation.Counters.Ports[0]
		before[i], after[i] = p.Before.Counters[i].ReadFinishedAt, p.After.Counters[i].ReadStartedAt
	}
	begin := before[0]
	if before[1].After(begin) {
		begin = before[1]
	}
	end := after[0]
	if after[1].Before(end) {
		end = after[1]
	}
	window := RDMAMeasurementWindow{StartedAt: begin.Add(10 * time.Millisecond), FinishedAt: end.Add(-10 * time.Millisecond)}
	if !window.StartedAt.Before(window.FinishedAt) {
		t.Fatal("fixture did not overlap")
	}
	return endpoints[0], endpoints[1], window, base, read
}

func TestCrossNodeRDMAEvidenceRead(t *testing.T) {
	src, dst, window, _, read := crossNodeRDMAFixture(t)
	calls := []hostidentity.ObservationScope{}
	got, err := ReadCrossNodeRDMAEvidence(context.Background(), src, dst, window, 5*time.Millisecond, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		calls = append(calls, scope)
		return read(ctx, scope)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(calls, []hostidentity.ObservationScope{src.Scope, dst.Scope}) ||
		got.Schema != "ccp.network.rdma-cross-node.v1" || got.MeasurementWindow != window ||
		got.ClockUncertaintyNanoseconds != int64(5*time.Millisecond) ||
		!got.CheckedAt.Before(got.ValidUntil) || got.ValidUntil.After(src.Evidence.expiresAt) || got.ValidUntil.After(dst.Evidence.expiresAt) {
		t.Fatalf("incorrect scoped bundle: %+v", got)
	}
	for i, ep := range []RDMACorrelationEndpoint{src, dst} {
		sample := []RDMACorrelationSample{got.Source, got.Destination}[i]
		if sample.Scope != ep.Scope || sample.HCA != ep.HCA || sample.Port != ep.Port || sample.NodeGUID != ep.NodeGUID ||
			sample.Consumption.EvidenceID != ep.Evidence.id || sample.Counter != []string{"port_xmit_data", "port_rcv_data"}[i] {
			t.Fatalf("incorrect scoped reference: %+v", sample)
		}
		var report HostRDMADiagnosticReport
		if err := json.Unmarshal(sample.Consumption.Report, &report); err != nil {
			t.Fatal(err)
		}
		p := report.Observation.Counters.Ports[0]
		if sample.BeforeReadFinishedAt != p.Before.Counters[i].ReadFinishedAt || sample.AfterReadStartedAt != p.After.Counters[i].ReadStartedAt ||
			p.Deltas[i].Delta == nil || *p.Deltas[i].Delta != 0 || got.ValidUntil.After(sample.Consumption.ValidUntil) {
			t.Fatalf("lost exact observation: %+v", sample)
		}
	}
	// The fixture window was inset by ten milliseconds from the raw
	// intersection; the actual coverage is inset by five.
	if !got.CoverageWindow.StartedAt.Equal(window.StartedAt.Add(-5*time.Millisecond)) ||
		!got.CoverageWindow.FinishedAt.Equal(window.FinishedAt.Add(5*time.Millisecond)) {
		t.Fatal("incorrect conservative coverage")
	}
	wire, err := json.Marshal(got)
	var decoded CrossNodeRDMAEvidence
	if err != nil || json.Unmarshal(wire, &decoded) != nil || !reflect.DeepEqual(got, decoded) {
		t.Fatalf("wire round trip: %v", err)
	}
	got.Source.Consumption.Report[0] = '!'
	if src.Evidence.report[0] != '{' {
		t.Fatal("mutated original evidence")
	}
}

func TestCrossNodeRDMAEvidenceRejectsInvalidScopeAndWindow(t *testing.T) {
	src, dst, window, _, read := crossNodeRDMAFixture(t)
	for _, name := range []string{"tenant", "provider", "cluster", "same host", "same node", "foreign handle", "empty scope", "invalid port", "wrong HCA", "wrong GUID", "missing counter", "zero interval", "reversed interval", "before coverage", "after coverage", "negative clock uncertainty", "excessive clock uncertainty"} {
		t.Run(name, func(t *testing.T) {
			a, b, w, uncertainty := src, dst, window, 5*time.Millisecond
			switch name {
			case "tenant":
				b.Scope.TenantID = "foreign"
			case "provider":
				b.Scope.ProviderID = "foreign"
			case "cluster":
				b.Scope.ClusterScope = "foreign"
			case "same host":
				b.Scope.HostID = a.Scope.HostID
			case "same node":
				b.Scope.NodeUID = a.Scope.NodeUID
			case "foreign handle":
				b.Evidence = a.Evidence
			case "empty scope":
				b.Scope = hostidentity.ObservationScope{}
			case "invalid port":
				b.Port = 0
			case "wrong HCA":
				b.HCA = "missing"
			case "wrong GUID":
				b.NodeGUID = "abcd:1234:5678:0001"
			case "missing counter":
				b.Port = 2
			case "zero interval":
				w.FinishedAt = w.StartedAt
			case "reversed interval":
				w.FinishedAt = w.StartedAt.Add(-time.Second)
			case "before coverage":
				w.StartedAt = w.StartedAt.Add(-time.Second)
			case "after coverage":
				w.FinishedAt = w.FinishedAt.Add(time.Second)
			case "negative clock uncertainty":
				uncertainty = -time.Nanosecond
			case "excessive clock uncertainty":
				uncertainty = time.Second
			}
			got, err := ReadCrossNodeRDMAEvidence(context.Background(), a, b, w, uncertainty, read)
			if err == nil || !reflect.DeepEqual(got, CrossNodeRDMAEvidence{}) {
				t.Fatalf("accepted %s: %+v %v", name, got, err)
			}
		})
	}
}

func TestCrossNodeRDMAEvidenceRejectsFailedRecheckAndShortExpiry(t *testing.T) {
	src, dst, window, base, read := crossNodeRDMAFixture(t)
	// A second read error must never return a partial source result.
	calls := 0
	got, err := ReadCrossNodeRDMAEvidence(context.Background(), src, dst, window, 0, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		calls++
		if scope == dst.Scope {
			return hostidentity.HostLivenessReceipt{}, errors.New("unavailable")
		}
		return read(ctx, scope)
	})
	if err == nil || calls != 2 || !reflect.DeepEqual(got, CrossNodeRDMAEvidence{}) {
		t.Fatalf("partial output: %+v %v", got, err)
	}
	// A fresh source receipt may shorten the first host's original expiry.
	// The entire join must honor that shorter deadline.
	var shortened time.Time
	got, err = ReadCrossNodeRDMAEvidence(context.Background(), src, dst, window, 0, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		if scope == src.Scope {
			r := freshNetworkHostReceipt(t, ctx, scope, base, 7, "lease-rv", time.Since(base)+100*time.Millisecond)
			_, shortened, _ = r.Window(scope, time.Now().UTC())
			return r, nil
		}
		deadline, ok := ctx.Deadline()
		if !ok || !deadline.Equal(shortened) || !deadline.Before(src.Evidence.expiresAt) {
			t.Fatalf("join did not inherit shortened source deadline: %v", deadline)
		}
		<-ctx.Done()
		return hostidentity.HostLivenessReceipt{}, ctx.Err()
	})
	if err == nil || !reflect.DeepEqual(got, CrossNodeRDMAEvidence{}) {
		t.Fatalf("expired join: %+v %v", got, err)
	}
	// A retained receipt from collection is not a fresh destination recheck.
	got, err = ReadCrossNodeRDMAEvidence(context.Background(), src, dst, window, 0, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		if scope == dst.Scope {
			return dst.Evidence.receipt, nil
		}
		return read(ctx, scope)
	})
	if err == nil || !reflect.DeepEqual(got, CrossNodeRDMAEvidence{}) {
		t.Fatalf("cached destination: %+v %v", got, err)
	}
}

func TestCrossNodeRDMAEvidenceRejectsDisjointWindows(t *testing.T) {
	src, dst, window, _, read := crossNodeRDMAFixture(t)
	// Collect a genuinely later second window; the first report's original
	// interval is unchanged and cannot cover a new measurement.
	route := hostRDMAFixture(t)
	route.Scope = dst.Scope
	if err := os.WriteFile(filepath.Join(route.SysfsRoot, "class/infiniband/mlx5_0/ports/1/counters/port_rcv_data"), []byte("101\n"), 0600); err != nil {
		t.Fatal(err)
	}
	next, err := ObserveHostRDMADiagnosticEvidence(context.Background(), route, read, 100*time.Millisecond, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	dst.Evidence = next
	got, err := ReadCrossNodeRDMAEvidence(context.Background(), src, dst, window, 0, read)
	if err == nil || !reflect.DeepEqual(got, CrossNodeRDMAEvidence{}) {
		t.Fatalf("joined nonoverlapping observations: %+v %v", got, err)
	}
}

func TestCrossNodeRDMAEvidencePreflightRejectsWithoutRead(t *testing.T) {
	src, dst, window, _, _ := crossNodeRDMAFixture(t)
	read := func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		t.Fatal("invalid pair or context reached reader")
		return hostidentity.HostLivenessReceipt{}, nil
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		dst  RDMACorrelationEndpoint
	}{
		{"cancelled", cancelled, dst},
		{"nil context", nil, dst},
		{"foreign handle", context.Background(), RDMACorrelationEndpoint{Scope: dst.Scope, HCA: dst.HCA, Port: dst.Port, NodeGUID: dst.NodeGUID, Evidence: src.Evidence}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ReadCrossNodeRDMAEvidence(tc.ctx, src, tc.dst, window, 0, read)
			if err == nil || !reflect.DeepEqual(got, CrossNodeRDMAEvidence{}) {
				t.Fatalf("invalid input: %+v %v", got, err)
			}
		})
	}
}

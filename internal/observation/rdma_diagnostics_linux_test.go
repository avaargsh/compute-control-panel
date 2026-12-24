package observation

import (
	"context"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

func diagnosticWindow(t *testing.T, before, after RDMAPortCounterSample) RDMACounterWindow {
	t.Helper()
	p, err := deriveRDMAPortWindow("mlx5_0", 1, "0123:4567:89ab:cdef", before, after)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	return RDMACounterWindow{Source: "linux-sysfs-rdma-counters", StartedAt: start, FinishedAt: start.Add(3 * time.Second),
		RequestedIntervalNanoseconds: int64(time.Second), RDMAClassPresent: true, Ports: []RDMAPortCounterWindow{p}}
}

func diagnosticSamples(before, after map[string]uint64) (RDMAPortCounterSample, RDMAPortCounterSample) {
	start := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	return testRDMASample(start, before), testRDMASample(start.Add(2*time.Second), after)
}

func completeDiagnosticValues() map[string]uint64 {
	out := map[string]uint64{}
	for _, spec := range rdmaCounterSpecs {
		out[spec.name] = 0
	}
	return out
}

func TestRDMADiagnosticsPositiveSignals(t *testing.T) {
	before, after := completeDiagnosticValues(), completeDiagnosticValues()
	after["port_xmit_data"], after["port_rcv_packets"] = 10, 2
	after["port_xmit_wait"], after["port_xmit_discards"], after["port_rcv_errors"] = 7, 3, 4
	after["symbol_error"], after["link_error_recovery"], after["link_downed"] = 1, 2, 1
	a, b := diagnosticSamples(before, after)
	window := diagnosticWindow(t, a, b)
	result, err := diagnoseRDMAWindow(window)
	if err != nil {
		t.Fatal(err)
	}
	if result.Coverage != "PORTS_OBSERVED" || len(result.Ports) != 1 {
		t.Fatal(result)
	}
	p := result.Ports[0]
	if p.HCA != "mlx5_0" || p.Port != 1 || p.NodeGUID != window.Ports[0].NodeGUID ||
		p.LinkBefore != "ACTIVE_LINK_UP_REPORTED" || p.LinkAfter != p.LinkBefore ||
		p.TrafficStatus != "TRAFFIC_INCREMENT_OBSERVED" || p.SignalStatus != "SIGNAL_INCREMENT_OBSERVED" ||
		p.ObservedCounters != 10 || len(p.UnavailableCounters) != 0 {
		t.Fatalf("unexpected diagnostic: %+v", p)
	}
	want := []RDMAFinding{
		{Code: "TRANSMIT_WAIT_TICKS_INCREASED", Counter: "port_xmit_wait"},
		{Code: "TRANSMIT_DISCARDS_INCREASED", Counter: "port_xmit_discards"},
		{Code: "RECEIVE_ERRORS_INCREASED", Counter: "port_rcv_errors"},
		{Code: "SYMBOL_ERRORS_INCREASED", Counter: "symbol_error"},
		{Code: "LINK_ERROR_RECOVERY_INCREASED", Counter: "link_error_recovery"},
		{Code: "LINK_DOWN_EVENTS_INCREASED", Counter: "link_downed"},
	}
	if !reflect.DeepEqual(p.Findings, want) {
		t.Fatalf("findings %+v want %+v", p.Findings, want)
	}
	// No per-port verdict of congestion or global bottleneck is generated.
	if p.WindowStatus != "OBSERVED" {
		t.Fatal(p.WindowStatus)
	}
}

func TestRDMADiagnosticsCoverageAndSuppression(t *testing.T) {
	for _, tc := range []string{"complete zero", "missing", "unsupported", "saturation", "overflow", "rollback", "metadata change", "source change", "partial positive", "partial traffic"} {
		t.Run(tc, func(t *testing.T) {
			a, b := completeDiagnosticValues(), completeDiagnosticValues()
			switch tc {
			case "missing", "unsupported":
				delete(b, "port_xmit_wait")
			case "saturation":
				a["port_xmit_wait"], b["port_xmit_wait"] = math.MaxUint32, math.MaxUint32
			case "overflow":
				b["port_xmit_data"] = math.MaxUint64 - 1
			case "rollback":
				a["port_rcv_packets"] = 1
				b["port_xmit_wait"] = 5
			case "metadata change", "source change":
				b["port_xmit_wait"] = 5
			case "partial positive":
				delete(b, "port_rcv_errors")
				b["port_xmit_wait"] = 2
			case "partial traffic":
				delete(b, "port_rcv_packets")
				b["port_xmit_data"] = 2
			}
			first, last := diagnosticSamples(a, b)
			switch tc {
			case "unsupported":
				for i := range last.Counters {
					if last.Counters[i].Name == "port_xmit_wait" {
						last.Counters[i].Status = "UNSUPPORTED"
					}
				}
			case "metadata change":
				last.State = "1: DOWN"
				last.PhysicalState = "3: Disabled"
			case "source change":
				last.CountersPresent = false
				last.Counters = testRDMASample(time.Time{}, nil).Counters
			}
			window := diagnosticWindow(t, first, last)
			d, err := diagnoseRDMAWindow(window)
			if err != nil {
				t.Fatal(err)
			}
			p := d.Ports[0]
			switch tc {
			case "complete zero":
				if p.SignalStatus != "NO_SIGNAL_INCREMENT_OBSERVED" || p.TrafficStatus != "NO_TRAFFIC_INCREMENT_OBSERVED" || p.ObservedCounters != 10 || len(p.Findings) != 0 {
					t.Fatal(p)
				}
			case "missing", "unsupported", "saturation":
				if p.SignalStatus != "INSUFFICIENT_SIGNAL_EVIDENCE" || p.TrafficStatus != "NO_TRAFFIC_INCREMENT_OBSERVED" || p.ObservedCounters != 9 || len(p.Findings) != 0 || len(p.UnavailableCounters) != 1 {
					t.Fatal(p)
				}
				want := "MISSING_OR_UNSUPPORTED"
				if tc == "saturation" {
					want = "POSSIBLE_SATURATION"
				}
				if p.UnavailableCounters[0].Name != "port_xmit_wait" || p.UnavailableCounters[0].Status != want {
					t.Fatal(p.UnavailableCounters)
				}
			case "overflow":
				if p.TrafficStatus != "INSUFFICIENT_TRAFFIC_EVIDENCE" || p.SignalStatus != "NO_SIGNAL_INCREMENT_OBSERVED" || p.UnavailableCounters[0].Status != "SCALED_DELTA_OVERFLOW" {
					t.Fatal(p)
				}
			case "rollback", "metadata change", "source change":
				if p.ObservedCounters != 0 || len(p.UnavailableCounters) != 10 || p.SignalStatus != "INSUFFICIENT_SIGNAL_EVIDENCE" || p.TrafficStatus != "INSUFFICIENT_TRAFFIC_EVIDENCE" || len(p.Findings) != 0 {
					t.Fatal(p)
				}
				if tc == "metadata change" && (p.LinkBefore != "ACTIVE_LINK_UP_REPORTED" || p.LinkAfter != "NON_ACTIVE_OR_NON_UP_REPORTED" || !p.MetadataChanged) {
					t.Fatal(p)
				}
			case "partial positive":
				if p.SignalStatus != "SIGNAL_INCREMENT_OBSERVED" || p.ObservedCounters != 9 || len(p.Findings) != 1 || p.Findings[0].Counter != "port_xmit_wait" {
					t.Fatal(p)
				}
			case "partial traffic":
				if p.TrafficStatus != "TRAFFIC_INCREMENT_OBSERVED" || p.ObservedCounters != 9 || len(p.Findings) != 0 {
					t.Fatal(p)
				}
			}
		})
	}
}

func TestRDMADiagnosticsLinkStates(t *testing.T) {
	for _, tc := range []struct{ logical, physical, want string }{
		{"4: ACTIVE", "5: LinkUp", "ACTIVE_LINK_UP_REPORTED"},
		{"1: DOWN", "3: Disabled", "NON_ACTIVE_OR_NON_UP_REPORTED"},
		{"2: INIT", "5: LinkUp", "NON_ACTIVE_OR_NON_UP_REPORTED"},
		{"3: ARMED", "5: LinkUp", "NON_ACTIVE_OR_NON_UP_REPORTED"},
		{"5: ACTIVE_DEFER", "5: LinkUp", "NON_ACTIVE_OR_NON_UP_REPORTED"},
		{"4: ACTIVE", "6: LinkErrorRecovery", "NON_ACTIVE_OR_NON_UP_REPORTED"},
		{"99: UNKNOWN", "5: LinkUp", "UNKNOWN_REPORTED_LINK_STATE"},
		{"4: UNKNOWN", "5: LinkUp", "UNKNOWN_REPORTED_LINK_STATE"},
		{"4: ACTIVE", "5: <unknown>", "UNKNOWN_REPORTED_LINK_STATE"},
	} {
		t.Run(tc.logical+"/"+tc.physical, func(t *testing.T) {
			a, b := diagnosticSamples(nil, nil)
			a.State, b.State = tc.logical, tc.logical
			a.PhysicalState, b.PhysicalState = tc.physical, tc.physical
			got, err := diagnoseRDMAWindow(diagnosticWindow(t, a, b))
			if err != nil || got.Ports[0].LinkBefore != tc.want || got.Ports[0].LinkAfter != tc.want {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
}

func TestRDMADiagnosticsRejectsInconsistentEvidence(t *testing.T) {
	for _, tc := range []string{"missing deltas", "invented delta", "incorrect derived unit", "wrong time window", "duplicate port", "absent class with port", "invalid raw status"} {
		t.Run(tc, func(t *testing.T) {
			a, b := diagnosticSamples(completeDiagnosticValues(), completeDiagnosticValues())
			w := diagnosticWindow(t, a, b)
			switch tc {
			case "missing deltas":
				w.Ports[0].Deltas = nil
			case "invented delta":
				v := uint64(1)
				w.Ports[0].Deltas[4].Delta = &v
			case "incorrect derived unit":
				w.Ports[0].Deltas[4].Unit = "percent"
			case "wrong time window":
				w.FinishedAt = w.StartedAt.Add(time.Millisecond)
			case "duplicate port":
				w.Ports = append(w.Ports, w.Ports[0])
			case "absent class with port":
				w.RDMAClassPresent = false
			case "invalid raw status":
				w.Ports[0].Before.Counters[4].Status = "ABSENT"
			}
			got, err := diagnoseRDMAWindow(w)
			if err == nil || !reflect.DeepEqual(got, RDMAWindowDiagnostics{}) {
				t.Fatalf("accepted invalid evidence %+v %v", got, err)
			}
		})
	}
}

func TestCollectAndObserveHostRDMADiagnostics(t *testing.T) {
	t.Run("local", func(t *testing.T) {
		got, err := CollectRDMADiagnostics(context.Background(), rdmaCounterFixture(t), 100*time.Millisecond)
		if err != nil || len(got.Observation.Ports) != 2 || len(got.Diagnostics.Ports) != 2 || got.Diagnostics.Ports[0].TrafficStatus != "INSUFFICIENT_TRAFFIC_EVIDENCE" {
			t.Fatalf("%+v %v", got, err)
		}
	})
	for _, present := range []bool{false, true} {
		t.Run("no ports", func(t *testing.T) {
			w := RDMACounterWindow{Source: "linux-sysfs-rdma-counters", RequestedIntervalNanoseconds: int64(time.Second), StartedAt: time.Now(), RDMAClassPresent: present, Ports: []RDMAPortCounterWindow{}}
			w.FinishedAt = w.StartedAt.Add(time.Second)
			got, err := diagnoseRDMAWindow(w)
			want := "RDMA_CLASS_ABSENT"
			if present {
				want = "NO_RDMA_PORTS_OBSERVED"
			}
			if err != nil || got.Coverage != want || got.Ports == nil || len(got.Ports) != 0 {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
	t.Run("host", func(t *testing.T) {
		route := hostRDMAFixture(t)
		base := time.Now().UTC().Add(-time.Second)
		calls := 0
		var expires time.Time
		got, err := ObserveHostRDMADiagnostics(context.Background(), route, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
			calls++
			r := freshNetworkHostReceipt(t, ctx, scope, base, 7, "lease-rv", 3*time.Second)
			if calls == 1 {
				_, expires, _ = r.Window(scope, time.Now().UTC())
			}
			return r, nil
		}, 100*time.Millisecond, 5*time.Second)
		if err != nil || calls != 2 || got.Observation.Scope != route.Scope || !got.Observation.ExpiresAt.Equal(expires) ||
			len(got.Diagnostics.Ports) != 2 || len(got.Observation.Relations) != 3 {
			t.Fatalf("%+v %v", got, err)
		}
	})
	t.Run("host changed", func(t *testing.T) {
		route := hostRDMAFixture(t)
		base := time.Now().UTC().Add(-time.Second)
		calls := 0
		got, err := ObserveHostRDMADiagnostics(context.Background(), route, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
			calls++
			return freshNetworkHostReceipt(t, ctx, scope, base, int64(calls), "lease-rv", 3*time.Second), nil
		}, 100*time.Millisecond, 5*time.Second)
		if err == nil || !reflect.DeepEqual(got, HostRDMADiagnosticReport{}) {
			t.Fatalf("accepted changed host: %+v %v", got, err)
		}
	})
}

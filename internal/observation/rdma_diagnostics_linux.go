package observation

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// RDMADiagnosticReport retains the exact local observations beside their
// diagnostic interpretation. It is not a host-bound or workload-bound report.
type RDMADiagnosticReport struct {
	Observation RDMACounterWindow     `json:"observation"`
	Diagnostics RDMAWindowDiagnostics `json:"diagnostics"`
}

// HostRDMADiagnosticReport retains the independently routed host observation
// and its original expiry. Diagnostics neither extend nor attest that scope.
type HostRDMADiagnosticReport struct {
	Observation HostRDMAObservation
	Diagnostics RDMAWindowDiagnostics
}

type RDMAWindowDiagnostics struct {
	// Coverage describes the observed source, not completeness or health.
	Coverage string                `json:"coverage"`
	Ports    []RDMAPortDiagnostics `json:"ports"`
}

type RDMAPortDiagnostics struct {
	HCA                 string                   `json:"hca"`
	Port                uint32                   `json:"port"`
	NodeGUID            string                   `json:"node_guid"`
	WindowStatus        string                   `json:"window_status"`
	LinkBefore          string                   `json:"link_before"`
	LinkAfter           string                   `json:"link_after"`
	MetadataChanged     bool                     `json:"metadata_changed"`
	TrafficStatus       string                   `json:"traffic_status"`
	SignalStatus        string                   `json:"signal_status"`
	ObservedCounters    int                      `json:"observed_counters"`
	UnavailableCounters []RDMACounterEvidenceGap `json:"unavailable_counters"`
	Findings            []RDMAFinding            `json:"findings"`
}

// The original port window contains both raw values, delta, unit, and
// timestamp. A finding points to one such counter, without copying its values
// or assigning cause, severity, threshold, capacity or workload attribution.
type RDMAFinding struct {
	Code    string `json:"code"`
	Counter string `json:"counter"`
}

type RDMACounterEvidenceGap struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

// CollectRDMADiagnostics uses the existing local read-only collection; no
// test load, counter resets, or network/device configuration is performed.
func CollectRDMADiagnostics(ctx context.Context, sysfsRoot string, interval time.Duration) (RDMADiagnosticReport, error) {
	window, err := CollectRDMACounterWindow(ctx, sysfsRoot, interval)
	if err != nil {
		return RDMADiagnosticReport{}, err
	}
	diagnostics, err := diagnoseRDMAWindow(window)
	if err != nil {
		return RDMADiagnosticReport{}, err
	}
	if err := ctx.Err(); err != nil {
		return RDMADiagnosticReport{}, err
	}
	return RDMADiagnosticReport{Observation: window, Diagnostics: diagnostics}, nil
}

// ObserveHostRDMADiagnostics uses a fresh existing liveness/topology
// observation. A failed bracket yields no diagnostics. It is an unmounted
// read-side projection, not an admission decision or performance benchmark.
func ObserveHostRDMADiagnostics(ctx context.Context, route HostNetworkRoute,
	readLiveness func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error),
	interval, maxWindow time.Duration,
) (HostRDMADiagnosticReport, error) {
	report, _, err := observeHostRDMADiagnostics(ctx, route, readLiveness, interval, maxWindow)
	return report, err
}

func observeHostRDMADiagnostics(ctx context.Context, route HostNetworkRoute,
	readLiveness func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error),
	interval, maxWindow time.Duration,
) (HostRDMADiagnosticReport, hostidentity.HostLivenessReceipt, error) {
	observation, receipt, err := observeHostRDMACounters(ctx, route, readLiveness, interval, maxWindow)
	if err != nil {
		return HostRDMADiagnosticReport{}, hostidentity.HostLivenessReceipt{}, err
	}
	diagnostics, err := diagnoseRDMAWindow(observation.Counters)
	if err != nil {
		return HostRDMADiagnosticReport{}, hostidentity.HostLivenessReceipt{}, err
	}
	if err := ctx.Err(); err != nil {
		return HostRDMADiagnosticReport{}, hostidentity.HostLivenessReceipt{}, err
	}
	if !time.Now().UTC().Before(observation.ExpiresAt) {
		return HostRDMADiagnosticReport{}, hostidentity.HostLivenessReceipt{}, errors.New("host RDMA observation expired during diagnosis")
	}
	return HostRDMADiagnosticReport{Observation: observation, Diagnostics: diagnostics}, receipt, nil
}

// Only collector-owned windows enter this internal projection. Repeat the
// existing delta derivation as a consistency check before interpreting any
// increments. This checks evidence shape, not authenticity or continuity.
func diagnoseRDMAWindow(window RDMACounterWindow) (RDMAWindowDiagnostics, error) {
	fail := func() (RDMAWindowDiagnostics, error) {
		return RDMAWindowDiagnostics{}, errors.New("inconsistent RDMA diagnostic evidence")
	}
	interval := time.Duration(window.RequestedIntervalNanoseconds)
	if window.Source != "linux-sysfs-rdma-counters" || interval < 100*time.Millisecond || interval > 30*time.Second ||
		window.StartedAt.IsZero() || window.FinishedAt.IsZero() || window.FinishedAt.Sub(window.StartedAt) < interval ||
		len(window.Ports) > 256 || (!window.RDMAClassPresent && len(window.Ports) != 0) {
		return fail()
	}
	out := RDMAWindowDiagnostics{Coverage: "PORTS_OBSERVED", Ports: make([]RDMAPortDiagnostics, 0, len(window.Ports))}
	if !window.RDMAClassPresent {
		out.Coverage = "RDMA_CLASS_ABSENT"
	} else if len(window.Ports) == 0 {
		out.Coverage = "NO_RDMA_PORTS_OBSERVED"
	}
	for i, p := range window.Ports {
		if p.HCA == "" || p.Port == 0 || p.NodeGUID == "" {
			return fail()
		}
		if i > 0 {
			prev := window.Ports[i-1]
			if prev.HCA > p.HCA || (prev.HCA == p.HCA && (prev.Port >= p.Port || prev.NodeGUID != p.NodeGUID)) {
				return fail()
			}
		}
		if !validDiagnosticSample(window, p.Before) || !validDiagnosticSample(window, p.After) {
			return fail()
		}
		derived, err := deriveRDMAPortWindow(p.HCA, p.Port, p.NodeGUID, p.Before, p.After)
		if err != nil || derived.Status != p.Status || !reflect.DeepEqual(derived.Deltas, p.Deltas) {
			return fail()
		}
		out.Ports = append(out.Ports, diagnoseRDMAPort(p))
	}
	return out, nil
}

func validDiagnosticSample(window RDMACounterWindow, sample RDMAPortCounterSample) bool {
	if len(sample.Counters) != len(rdmaCounterSpecs) {
		return false
	}
	for i, r := range sample.Counters {
		if r.Name != rdmaCounterSpecs[i].name || (!sample.CountersPresent && r.Status != "ABSENT") {
			return false
		}
		switch r.Status {
		case "REPORTED":
			if r.RawValue == nil || r.ReadStartedAt.IsZero() || r.ReadFinishedAt.IsZero() {
				return false
			}
		case "ABSENT", "UNSUPPORTED":
			if r.RawValue != nil {
				return false
			}
		default:
			return false
		}
		if r.ReadStartedAt.IsZero() != r.ReadFinishedAt.IsZero() ||
			(!r.ReadStartedAt.IsZero() && (r.ReadStartedAt.UTC().Before(window.StartedAt.UTC()) ||
				r.ReadFinishedAt.UTC().Before(r.ReadStartedAt.UTC()) || r.ReadFinishedAt.UTC().After(window.FinishedAt.UTC()))) {
			return false
		}
	}
	return true
}

func diagnoseRDMAPort(p RDMAPortCounterWindow) RDMAPortDiagnostics {
	out := RDMAPortDiagnostics{
		HCA: p.HCA, Port: p.Port, NodeGUID: p.NodeGUID, WindowStatus: p.Status,
		LinkBefore: reportedRDMALinkState(p.Before), LinkAfter: reportedRDMALinkState(p.After),
		MetadataChanged:     !sameRDMAPortMetadata(p.Before, p.After),
		UnavailableCounters: []RDMACounterEvidenceGap{}, Findings: []RDMAFinding{},
	}
	trafficCount, signalCount := 0, 0
	trafficIncrement := false
	for _, d := range p.Deltas {
		if d.Status != "OBSERVED_DELTA" {
			out.UnavailableCounters = append(out.UnavailableCounters, RDMACounterEvidenceGap{Name: d.Name, Status: d.Status})
			continue
		}
		out.ObservedCounters++
		// d.Delta is non-nil only because the existing derivation was checked.
		code := rdmaDiagnosticSignal(d.Name)
		if code == "" {
			// The remaining four fixed ABI counters are data and packets.
			trafficCount++
			trafficIncrement = trafficIncrement || *d.Delta > 0
		} else {
			signalCount++
			if *d.Delta > 0 {
				out.Findings = append(out.Findings, RDMAFinding{Code: code, Counter: d.Name})
			}
		}
	}
	switch {
	case trafficIncrement:
		out.TrafficStatus = "TRAFFIC_INCREMENT_OBSERVED"
	case trafficCount == 4:
		out.TrafficStatus = "NO_TRAFFIC_INCREMENT_OBSERVED"
	default:
		out.TrafficStatus = "INSUFFICIENT_TRAFFIC_EVIDENCE"
	}
	switch {
	case len(out.Findings) > 0:
		out.SignalStatus = "SIGNAL_INCREMENT_OBSERVED"
	case signalCount == 6:
		out.SignalStatus = "NO_SIGNAL_INCREMENT_OBSERVED"
	default:
		out.SignalStatus = "INSUFFICIENT_SIGNAL_EVIDENCE"
	}
	return out
}

func rdmaDiagnosticSignal(counter string) string {
	switch counter {
	case "port_xmit_wait":
		return "TRANSMIT_WAIT_TICKS_INCREASED"
	case "port_xmit_discards":
		return "TRANSMIT_DISCARDS_INCREASED"
	case "port_rcv_errors":
		return "RECEIVE_ERRORS_INCREASED"
	case "symbol_error":
		return "SYMBOL_ERRORS_INCREASED"
	case "link_error_recovery":
		return "LINK_ERROR_RECOVERY_INCREASED"
	case "link_downed":
		return "LINK_DOWN_EVENTS_INCREASED"
	default:
		return ""
	}
}

// Recognize exact Linux core sysfs strings only. An active/link-up report
// says nothing about health, speed, eligibility, or transport reachability.
func reportedRDMALinkState(sample RDMAPortCounterSample) string {
	if sample.State == "4: ACTIVE" && sample.PhysicalState == "5: LinkUp" {
		return "ACTIVE_LINK_UP_REPORTED"
	}
	switch sample.State {
	case "1: DOWN", "2: INIT", "3: ARMED", "5: ACTIVE_DEFER":
		return "NON_ACTIVE_OR_NON_UP_REPORTED"
	}
	switch sample.PhysicalState {
	case "1: Sleep", "2: Polling", "3: Disabled", "4: PortConfigurationTraining", "6: LinkErrorRecovery", "7: Phy Test":
		return "NON_ACTIVE_OR_NON_UP_REPORTED"
	}
	return "UNKNOWN_REPORTED_LINK_STATE"
}

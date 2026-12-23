package observation

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// RDMACorrelationEndpoint selects an independently authorized local port
// and its collector-owned evidence. Equal HCA names/GUIDs on two hosts
// do not establish physical identity or fabric adjacency.
type RDMACorrelationEndpoint struct {
	Scope    hostidentity.ObservationScope
	HCA      string
	Port     uint32
	NodeGUID string
	Evidence HostRDMADiagnosticEvidence
}

// RDMAMeasurementWindow is a caller-provided interval on an independently
// established common clock. It does not prove that a benchmark ran.
type RDMAMeasurementWindow struct {
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
}

type RDMACorrelationSample struct {
	Scope                hostidentity.ObservationScope `json:"scope"`
	HCA                  string                        `json:"hca"`
	Port                 uint32                        `json:"port"`
	NodeGUID             string                        `json:"node_guid"`
	Counter              string                        `json:"counter"`
	BeforeReadFinishedAt time.Time                     `json:"before_read_finished_at"`
	AfterReadStartedAt   time.Time                     `json:"after_read_started_at"`
	Consumption          HostRDMADiagnosticConsumption `json:"consumption"`
}

// CrossNodeRDMAEvidence is a temporal coverage join of two original host
// reports, not a benchmark result, path binding or traffic attribution.
// The counter increments are for their own sampling spans, not the common
// coverage interval. No difference, loss ratio or throughput is inferred.
type CrossNodeRDMAEvidence struct {
	Schema                      string                `json:"schema"`
	MeasurementWindow           RDMAMeasurementWindow `json:"measurement_window"`
	CoverageWindow              RDMAMeasurementWindow `json:"coverage_window"`
	ClockUncertaintyNanoseconds int64                 `json:"clock_uncertainty_nanoseconds"`
	CheckedAt                   time.Time             `json:"checked_at"`
	ValidUntil                  time.Time             `json:"valid_until"`
	Source                      RDMACorrelationSample `json:"source"`
	Destination                 RDMACorrelationSample `json:"destination"`
}

// ReadCrossNodeRDMAEvidence requires distinct hosts and Node UIDs within
// one tenant/provider/cluster. The caller must authorize both full host
// reports, independently provision the endpoint mapping and route the
// liveness reads. clockUncertainty is an independently established bound
// on each reader's clock offset relative to the measurement interval clock.
// Both selected data counters must have comparable observations bracketing
// the entire measurement interval after shrinking their read-time spans by
// that bound. No claim is made about hardware counter update times.
func ReadCrossNodeRDMAEvidence(ctx context.Context, source, destination RDMACorrelationEndpoint,
	window RDMAMeasurementWindow, clockUncertainty time.Duration,
	readLiveness func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error),
) (CrossNodeRDMAEvidence, error) {
	fail := func() (CrossNodeRDMAEvidence, error) {
		return CrossNodeRDMAEvidence{}, errors.New("unproven cross-node RDMA evidence")
	}
	a, b := source.Scope, destination.Scope
	if ctx == nil || readLiveness == nil || !a.Valid() || !b.Valid() ||
		a.TenantID != b.TenantID || a.ProviderID != b.ProviderID || a.ClusterScope != b.ClusterScope ||
		a.HostID == b.HostID || a.NodeUID == b.NodeUID ||
		a != source.Evidence.scope || b != destination.Evidence.scope ||
		!validRDMACorrelationPort(source) || !validRDMACorrelationPort(destination) ||
		window.StartedAt.IsZero() || !window.StartedAt.Before(window.FinishedAt) ||
		clockUncertainty < 0 || ctx.Err() != nil {
		return fail()
	}
	// Both original deadlines bound the join from the first read onward.
	ctx, cancel := context.WithDeadline(ctx, earlierNetworkTime(source.Evidence.expiresAt, destination.Evidence.expiresAt))
	defer cancel()
	src, err := readRDMACorrelationSample(ctx, source, "port_xmit_data", readLiveness)
	if err != nil {
		return fail()
	}
	// The first fresh recheck may have shortened its original expiry.
	ctx, cancelFirst := context.WithDeadline(ctx, src.Consumption.ValidUntil)
	defer cancelFirst()
	dst, err := readRDMACorrelationSample(ctx, destination, "port_rcv_data", readLiveness)
	if err != nil {
		return fail()
	}
	begin := src.BeforeReadFinishedAt
	if dst.BeforeReadFinishedAt.After(begin) {
		begin = dst.BeforeReadFinishedAt
	}
	coverage := RDMAMeasurementWindow{
		StartedAt:  begin.Add(clockUncertainty),
		FinishedAt: earlierNetworkTime(src.AfterReadStartedAt, dst.AfterReadStartedAt).Add(-clockUncertainty),
	}
	validUntil := earlierNetworkTime(src.Consumption.ValidUntil, dst.Consumption.ValidUntil)
	checkedAt := time.Now().UTC()
	if coverage.StartedAt.After(window.StartedAt) || coverage.FinishedAt.Before(window.FinishedAt) ||
		checkedAt.Before(src.Consumption.CheckedAt) || checkedAt.Before(dst.Consumption.CheckedAt) ||
		!checkedAt.Before(validUntil) || ctx.Err() != nil {
		return fail()
	}
	return CrossNodeRDMAEvidence{
		Schema: "ccp.network.rdma-cross-node.v1", MeasurementWindow: window, CoverageWindow: coverage,
		ClockUncertaintyNanoseconds: int64(clockUncertainty), CheckedAt: checkedAt, ValidUntil: validUntil,
		Source: src, Destination: dst,
	}, nil
}

func validRDMACorrelationPort(ep RDMACorrelationEndpoint) bool {
	return ep.HCA != "" && ep.Port != 0 && ep.NodeGUID != ""
}

func readRDMACorrelationSample(ctx context.Context, ep RDMACorrelationEndpoint, counter string,
	readLiveness func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error),
) (RDMACorrelationSample, error) {
	fail := func() (RDMACorrelationSample, error) {
		return RDMACorrelationSample{}, errors.New("unproven RDMA endpoint counter")
	}
	view, err := ep.Evidence.Read(ctx, ep.Scope, readLiveness)
	if err != nil {
		return fail()
	}
	var report HostRDMADiagnosticReport
	if err := json.Unmarshal(view.Report, &report); err != nil || report.Observation.Scope != ep.Scope {
		return fail()
	}
	for _, p := range report.Observation.Counters.Ports {
		if p.HCA != ep.HCA || p.Port != ep.Port || p.NodeGUID != ep.NodeGUID {
			continue
		}
		for i, d := range p.Deltas {
			if d.Name != counter {
				continue
			}
			if d.Status != "OBSERVED_DELTA" || d.Delta == nil || d.Unit != "bytes" ||
				i >= len(p.Before.Counters) || i >= len(p.After.Counters) {
				return fail()
			}
			a, b := p.Before.Counters[i], p.After.Counters[i]
			if a.Name != counter || b.Name != counter || a.ReadFinishedAt.IsZero() || !a.ReadFinishedAt.Before(b.ReadStartedAt) {
				return fail()
			}
			return RDMACorrelationSample{
				Scope: ep.Scope, HCA: ep.HCA, Port: ep.Port, NodeGUID: ep.NodeGUID, Counter: counter,
				BeforeReadFinishedAt: a.ReadFinishedAt, AfterReadStartedAt: b.ReadStartedAt, Consumption: view,
			}, nil
		}
	}
	return fail()
}

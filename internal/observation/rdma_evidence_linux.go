package observation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// HostRDMADiagnosticEvidence is an opaque, in-process handle to a successful
// local diagnostic collection. It is not a credential or a portable receipt.
// Its zero value cannot be consumed.
type HostRDMADiagnosticEvidence struct {
	scope      hostidentity.ObservationScope
	expiresAt  time.Time
	finishedAt time.Time
	receipt    hostidentity.HostLivenessReceipt
	report     []byte
	id         string
}

// HostRDMADiagnosticConsumption is a read-side snapshot, not an attestation.
// ValidUntil is exclusive; it may be earlier than the report's original
// expiry. EvidenceID hashes the exact Report bytes, not the envelope.
type HostRDMADiagnosticConsumption struct {
	Schema     string          `json:"schema"`
	EvidenceID string          `json:"evidence_id"`
	CheckedAt  time.Time       `json:"checked_at"`
	ValidUntil time.Time       `json:"valid_until"`
	Report     json.RawMessage `json:"report"`
}

// ObserveHostRDMADiagnosticEvidence collects rather than imports a report.
// As with ObserveHostRDMADiagnostics, route provisioning, consumer
// authorization and clock verification are the caller's responsibility.
func ObserveHostRDMADiagnosticEvidence(ctx context.Context, route HostNetworkRoute,
	readLiveness func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error),
	interval, maxWindow time.Duration,
) (HostRDMADiagnosticEvidence, error) {
	report, receipt, err := observeHostRDMADiagnostics(ctx, route, readLiveness, interval, maxWindow)
	if err != nil {
		return HostRDMADiagnosticEvidence{}, err
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return HostRDMADiagnosticEvidence{}, err
	}
	sum := sha256.Sum256(raw)
	now := time.Now().UTC()
	if ctx.Err() != nil || now.Before(report.Observation.TopologyAfter.FinishedAt) || !now.Before(report.Observation.ExpiresAt) {
		return HostRDMADiagnosticEvidence{}, errors.New("unproven RDMA diagnostic evidence")
	}
	return HostRDMADiagnosticEvidence{
		scope: report.Observation.Scope, expiresAt: report.Observation.ExpiresAt,
		finishedAt: report.Observation.TopologyAfter.FinishedAt, receipt: receipt,
		report: raw, id: "sha256:" + hex.EncodeToString(sum[:]),
	}, nil
}

// Read revalidates the original host receipt using a fresh authorized
// reader for the exact independently authorized expected scope. No report
// is returned if the scope, source tuple or validity window disagrees.
// This does not reobserve hardware or fence revocation. Each consumption
// requires a new read; a snapshot is not a reusable authorization token.
func (e HostRDMADiagnosticEvidence) Read(ctx context.Context, expected hostidentity.ObservationScope,
	readLiveness func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error),
) (HostRDMADiagnosticConsumption, error) {
	fail := func() (HostRDMADiagnosticConsumption, error) {
		return HostRDMADiagnosticConsumption{}, errors.New("unproven RDMA diagnostic evidence")
	}
	started := time.Now().UTC()
	if ctx == nil || readLiveness == nil || !expected.Valid() || expected != e.scope ||
		len(e.report) == 0 || e.id == "" || e.finishedAt.IsZero() ||
		started.Before(e.finishedAt) || !started.Before(e.expiresAt) || ctx.Err() != nil {
		return fail()
	}
	ctx, cancel := context.WithDeadline(ctx, e.expiresAt)
	defer cancel()
	if ctx.Err() != nil {
		return fail()
	}
	current, err := readLiveness(ctx, expected)
	if err != nil || ctx.Err() != nil {
		return fail()
	}
	now := time.Now().UTC()
	currentAt, _, ok := current.Window(expected, now)
	if !ok || currentAt.Before(started) {
		return fail()
	}
	rechecked, ok := hostidentity.RecheckHostLivenessReceipt(expected, e.receipt, current, now)
	if !ok {
		return fail()
	}
	_, receiptExpiry, ok := rechecked.Window(expected, now)
	if !ok {
		return fail()
	}
	validUntil := earlierNetworkTime(e.expiresAt, receiptExpiry)
	report := bytes.Clone(e.report)
	checkedAt := time.Now().UTC()
	if checkedAt.Before(now) || !checkedAt.Before(validUntil) || ctx.Err() != nil {
		return fail()
	}
	return HostRDMADiagnosticConsumption{
		Schema: "ccp.network.rdma-diagnostics.v1", EvidenceID: e.id,
		CheckedAt: checkedAt, ValidUntil: validUntil, Report: report,
	}, nil
}

package observation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

func collectDiagnosticEvidenceFixture(t *testing.T) (HostRDMADiagnosticEvidence, HostNetworkRoute, time.Time, hostidentity.HostLivenessReceipt, time.Time) {
	t.Helper()
	route := hostRDMAFixture(t)
	base := time.Now().UTC().Add(-time.Second)
	var last hostidentity.HostLivenessReceipt
	var firstExpiry time.Time
	calls := 0
	evidence, err := ObserveHostRDMADiagnosticEvidence(context.Background(), route, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		calls++
		last = freshNetworkHostReceipt(t, ctx, scope, base, 7, "lease-rv", 5*time.Second)
		if calls == 1 {
			_, firstExpiry, _ = last.Window(scope, time.Now().UTC())
		}
		return last, nil
	}, 100*time.Millisecond, 10*time.Second)
	if err != nil || calls != 2 {
		t.Fatalf("collection failed: %v calls=%d", err, calls)
	}
	return evidence, route, base, last, firstExpiry
}

func TestHostRDMADiagnosticEvidenceRead(t *testing.T) {
	evidence, route, base, _, firstExpiry := collectDiagnosticEvidenceFixture(t)
	var receiptExpiry time.Time
	read := func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		r := freshNetworkHostReceipt(t, ctx, scope, base, 7, "lease-rv", 2*time.Second)
		_, receiptExpiry, _ = r.Window(scope, time.Now().UTC())
		return r, nil
	}
	view, err := evidence.Read(context.Background(), route.Scope, read)
	if err != nil {
		t.Fatal(err)
	}
	if view.Schema != "ccp.network.rdma-diagnostics.v1" || !view.ValidUntil.Equal(receiptExpiry) ||
		view.ValidUntil.After(firstExpiry) || !view.CheckedAt.Before(view.ValidUntil) {
		t.Fatalf("bad consumption: %+v", view)
	}
	sum := sha256.Sum256(view.Report)
	if view.EvidenceID != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Fatal("digest does not cover the exact report")
	}
	var report HostRDMADiagnosticReport
	if err := json.Unmarshal(view.Report, &report); err != nil {
		t.Fatal(err)
	}
	if report.Observation.Scope != route.Scope || !report.Observation.ExpiresAt.Equal(firstExpiry) ||
		len(report.Observation.Relations) != 3 || len(report.Observation.Counters.Ports) != 2 ||
		len(report.Diagnostics.Ports) != 2 || !report.Observation.TopologyAfter.FinishedAt.Before(view.CheckedAt) {
		t.Fatalf("lost source evidence %+v", report)
	}
	value := report.Observation.Counters.Ports[0].Before.Counters[0].RawValue
	if value == nil || *value != 100 || report.Diagnostics.Ports[0].HCA != report.Observation.Counters.Ports[0].HCA ||
		report.Diagnostics.Ports[0].SignalStatus != "INSUFFICIENT_SIGNAL_EVIDENCE" {
		t.Fatalf("missing raw data or incorrect diagnostic %+v", report.Diagnostics)
	}
	serialized, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var decoded HostRDMADiagnosticConsumption
	if err := json.Unmarshal(serialized, &decoded); err != nil || !bytes.Equal(decoded.Report, view.Report) || decoded.EvidenceID != view.EvidenceID {
		t.Fatalf("wire contract: %v", err)
	}
	original := bytes.Clone(view.Report)
	view.Report[0] = '!'
	second, err := evidence.Read(context.Background(), route.Scope, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		return freshNetworkHostReceipt(t, ctx, scope, base, 7, "lease-rv", 10*time.Second), nil
	})
	if err != nil || !bytes.Equal(second.Report, original) || second.EvidenceID != view.EvidenceID ||
		!second.ValidUntil.Equal(firstExpiry) {
		t.Fatalf("mutated report or extended original expiry: %v", err)
	}
}

func TestHostRDMADiagnosticEvidenceRejectsForeignScopes(t *testing.T) {
	evidence, route, base, _, _ := collectDiagnosticEvidenceFixture(t)
	for _, field := range []string{"tenant", "host", "provider", "cluster", "node", "empty"} {
		t.Run(field, func(t *testing.T) {
			scope := route.Scope
			switch field {
			case "tenant":
				scope.TenantID = "foreign"
			case "host":
				scope.HostID = "foreign"
			case "provider":
				scope.ProviderID = "foreign"
			case "cluster":
				scope.ClusterScope = "foreign"
			case "node":
				scope.NodeUID = "foreign"
			case "empty":
				scope = hostidentity.ObservationScope{}
			}
			got, err := evidence.Read(context.Background(), scope, func(ctx context.Context, s hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
				t.Fatal("foreign scope reached source reader")
				return freshNetworkHostReceipt(t, ctx, s, base, 7, "lease-rv", 5*time.Second), nil
			})
			if err == nil || !reflect.DeepEqual(got, HostRDMADiagnosticConsumption{}) {
				t.Fatalf("disclosed foreign evidence: %+v %v", got, err)
			}
		})
	}
}

func TestHostRDMADiagnosticEvidenceRejectsChangedOrCachedReceipt(t *testing.T) {
	evidence, route, base, cached, _ := collectDiagnosticEvidenceFixture(t)
	for _, tc := range []string{"cached", "sequence", "recorded time", "lease version", "wrong receipt scope", "reader error", "invalid receipt", "cancel after read"} {
		t.Run(tc, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			got, err := evidence.Read(ctx, route.Scope, func(ctx context.Context, s hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
				seq, lease, at := int64(7), "lease-rv", base
				switch tc {
				case "cached":
					return cached, nil
				case "sequence":
					seq++
				case "recorded time":
					at = base.Add(time.Millisecond)
				case "lease version":
					lease = "changed"
				case "wrong receipt scope":
					s.NodeUID = "different"
				case "reader error":
					return hostidentity.HostLivenessReceipt{}, errors.New("failed")
				case "invalid receipt":
					return hostidentity.HostLivenessReceipt{}, nil
				}
				r := freshNetworkHostReceipt(t, ctx, s, at, seq, lease, 5*time.Second)
				if tc == "cancel after read" {
					cancel()
				}
				return r, nil
			})
			if err == nil || !reflect.DeepEqual(got, HostRDMADiagnosticConsumption{}) {
				t.Fatalf("accepted %s: %+v %v", tc, got, err)
			}
		})
	}
}

func TestHostRDMADiagnosticEvidenceRejectsInvalidAndExpiredHandles(t *testing.T) {
	evidence, route, base, _, _ := collectDiagnosticEvidenceFixture(t)
	read := func(ctx context.Context, s hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		t.Fatal("invalid handle or context reached reader")
		return freshNetworkHostReceipt(t, ctx, s, base, 7, "lease-rv", 5*time.Second), nil
	}
	marshalled, err := json.Marshal(evidence)
	if err != nil || string(marshalled) != "{}" {
		t.Fatalf("handle is not an opaque in-process value: %s %v", marshalled, err)
	}
	var imported HostRDMADiagnosticEvidence
	if err := json.Unmarshal(marshalled, &imported); err != nil {
		t.Fatal(err)
	}
	expired := evidence
	expired.expiresAt = time.Now().UTC().Add(-time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name   string
		handle HostRDMADiagnosticEvidence
		ctx    context.Context
		reader func(context.Context, hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error)
	}{
		{"zero", HostRDMADiagnosticEvidence{}, context.Background(), read},
		{"imported", imported, context.Background(), read},
		{"expired", expired, context.Background(), read},
		{"cancelled", evidence, ctx, read},
		{"nil context", evidence, nil, read},
		{"nil reader", evidence, context.Background(), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.handle.Read(tc.ctx, route.Scope, tc.reader)
			if err == nil || !reflect.DeepEqual(got, HostRDMADiagnosticConsumption{}) {
				t.Fatalf("accepted %+v %v", got, err)
			}
		})
	}
}

func TestHostRDMADiagnosticEvidenceExpiresWhileReading(t *testing.T) {
	evidence, route, _, cached, _ := collectDiagnosticEvidenceFixture(t)
	evidence.expiresAt = time.Now().UTC().Add(100 * time.Millisecond)
	got, err := evidence.Read(context.Background(), route.Scope, func(ctx context.Context, _ hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		deadline, ok := ctx.Deadline()
		if !ok || !deadline.Equal(evidence.expiresAt) {
			t.Fatalf("reader did not receive evidence deadline: %v", deadline)
		}
		<-ctx.Done()
		return cached, nil
	})
	if err == nil || !reflect.DeepEqual(got, HostRDMADiagnosticConsumption{}) {
		t.Fatalf("disclosed expired evidence: %+v %v", got, err)
	}
}

func TestHostRDMADiagnosticEvidenceCollectionFailure(t *testing.T) {
	route := hostRDMAFixture(t)
	base := time.Now().UTC().Add(-time.Second)
	calls := 0
	evidence, err := ObserveHostRDMADiagnosticEvidence(context.Background(), route, func(ctx context.Context, scope hostidentity.ObservationScope) (hostidentity.HostLivenessReceipt, error) {
		calls++
		return freshNetworkHostReceipt(t, ctx, scope, base, int64(calls), "lease-rv", 5*time.Second), nil
	}, 100*time.Millisecond, 10*time.Second)
	if err == nil || calls != 2 || !reflect.DeepEqual(evidence, HostRDMADiagnosticEvidence{}) {
		t.Fatalf("created evidence from a changed bracket: %v calls=%d", err, calls)
	}
}

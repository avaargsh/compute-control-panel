package httpapi

import (
	"context"
	"errors"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

func TestDurableDRAHistoricalResolverRejectsUntrustedRoutes(t *testing.T) {
	principal := draReceiptTestPrincipal()
	event := draReceiptTestSigned().Event
	route := DRAHistoricalEvidenceRoute{
		TenantID: principal.TenantID, ProviderID: "provider-a", ClusterID: event.ClusterID,
		Namespace:  event.ClaimNamespace,
		Bindings:   &provider.PostgresKueueJobBindingStore{},
		Operations: &postgres.Repository{},
		Kubernetes: &provider.KubernetesObservationReader{},
		VerifyHistory: func(context.Context, provider.KueuePreDeleteDRASnapshot, provider.KueueQueueBindingEvidence, postgres.HistoricalReleaseOperations) error {
			t.Fatal("untrusted route reached history verification")
			return nil
		},
	}
	if _, err := NewDurableDRAHistoricalResolver(nil); err == nil {
		t.Fatal("empty routes accepted")
	}
	if _, err := NewDurableDRAHistoricalResolver([]DRAHistoricalEvidenceRoute{route, route}); err == nil {
		t.Fatal("duplicate route accepted")
	}
	missing := route
	missing.VerifyHistory = nil
	if _, err := NewDurableDRAHistoricalResolver([]DRAHistoricalEvidenceRoute{missing}); err == nil {
		t.Fatal("missing history authority accepted")
	}
	resolver, err := NewDurableDRAHistoricalResolver([]DRAHistoricalEvidenceRoute{route})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tenant", "provider", "cluster", "namespace", "service"} {
		t.Run(name, func(t *testing.T) {
			p, e, providerID := principal, event, route.ProviderID
			switch name {
			case "tenant":
				p.TenantID = "other"
			case "provider":
				providerID = "other"
			case "cluster":
				e.ClusterID = "other"
			case "namespace":
				e.ClaimNamespace = "other"
			case "service":
				p.Service = "agent-runtime"
			}
			got, err := resolver.ResolveDRAReceiptEvidence(context.Background(), p, providerID, e)
			if !errors.Is(err, provider.ErrDRAReceiptSourceUntrusted) || got.Create.ID != "" {
				t.Fatalf("untrusted route was not rejected: %+v err=%v", got, err)
			}
		})
	}
}

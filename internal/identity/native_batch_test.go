package identity

import (
	"strings"
	"testing"
)

func TestNativeBatchGrantIsDedicatedAndExact(t *testing.T) {
	g := NativeBatchGrant{Subject: "spiffe://cluster.local/ns/compute-control-panel/sa/native-operator", TenantID: "tenant", ProjectID: "project", ProviderID: "provider", PoolID: "pool", CapabilityDigest: "sha256:" + strings.Repeat("a", 64)}
	p := WorkloadPrincipal{Subject: g.Subject, TenantID: g.TenantID, Service: NativeBatchService, ProjectIDs: []string{g.ProjectID}}
	if g.Validate() != nil || !g.Allows(p, g.ProjectID, NativeBatchService, NativeBatchResourceType) {
		t.Fatal("exact native grant rejected")
	}
	for _, subject := range []string{"spiffe://cluster.local/ns/agent-runtime/sa/native-operator", "spiffe://cluster.local/ns/compute-control-panel/sa/*", "spiffe://cluster.local:443/ns/compute-control-panel/sa/native-operator", "spiffe://cluster.local/ns/compute-control-panel/sa/native-operator/extra", "spiffe://cluster.local/ns/compute-control-panel/sa/../native-operator"} {
		bad := g
		bad.Subject = subject
		if bad.Validate() == nil {
			t.Fatalf("non-dedicated or malformed subject accepted: %s", subject)
		}
	}
	for _, principal := range []WorkloadPrincipal{
		{Subject: "spiffe://cluster.local/ns/compute-control-panel/sa/other", TenantID: g.TenantID, Service: NativeBatchService, ProjectIDs: p.ProjectIDs},
		{Subject: g.Subject, TenantID: "another", Service: NativeBatchService, ProjectIDs: p.ProjectIDs},
		{Subject: g.Subject, TenantID: g.TenantID, Service: "agent-runtime", ProjectIDs: p.ProjectIDs},
		{Subject: g.Subject, TenantID: g.TenantID, Service: NativeBatchService, ProjectIDs: []string{"other"}},
	} {
		if g.Allows(principal, g.ProjectID, NativeBatchService, NativeBatchResourceType) {
			t.Fatal("scope substitution accepted")
		}
	}
	if g.Allows(p, g.ProjectID, "agent-runtime", "run") || g.Allows(p, "other", NativeBatchService, NativeBatchResourceType) {
		t.Fatal("native authority expanded")
	}
}

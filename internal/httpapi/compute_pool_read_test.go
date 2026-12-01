package httpapi

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
)

type poolTestAuth struct {
	referenceTestAuth
	expected pd.InventoryPoolBinding
}

func (a *poolTestAuth) AuthorizeComputePoolRead(_ context.Context, _ WorkloadPrincipal, binding pd.InventoryPoolBinding) error {
	if a.deny || binding != a.expected {
		return errors.New("pool grant denied")
	}
	return nil
}

// Generate independently signed fixture evidence through the real PD signing
// functions. The HTTP test must not fabricate a verified InventoryPoolView.
func poolHTTPFixture(t *testing.T, now time.Time) (pd.InventoryPoolBinding, pd.InventoryPoolAuthority, pd.InventoryPoolEvidence) {
	t.Helper()
	binding := pd.InventoryPoolBinding{
		Scope:      pd.Scope{Tenant: "tenant-a", Project: "project-a", Pool: "pool-a", Model: "model-a", GPU: "gpu-a", Shape: "shape-a", Fabric: "fabric-a"},
		ProviderID: "provider-a", ClusterUID: "cluster-uid-a",
	}
	makeSource := func(name string) (pd.SourceMeta, pd.SourcePolicy, ed25519.PrivateKey) {
		pub, key, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		meta := pd.SourceMeta{
			Scope: binding.Scope, ProviderID: binding.ProviderID, ClusterUID: binding.ClusterUID,
			KeyID: name + "-key", AdapterID: name + "-adapter", PoolRevision: 1, TopologyRevision: 1,
			ObservedAtMillis: now.UnixMilli(),
		}
		policy := pd.SourcePolicy{
			Scope: meta.Scope, ProviderID: meta.ProviderID, ClusterUID: meta.ClusterUID,
			KeyID: meta.KeyID, AdapterID: meta.AdapterID, PublicKey: pub,
			ValidFrom: now.Add(-time.Minute), ValidUntil: now.Add(time.Minute), MaxAge: time.Minute,
		}
		return meta, policy, key
	}
	im, ip, ik := makeSource("inventory")
	am, ap, ak := makeSource("alias")
	hm, hp, hk := makeSource("health")
	om, op, ok := makeSource("occupancy")
	device := pd.DeviceArtifactIdentity{
		PhysicalUID: "physical-a", NodeUID: "node-a", Driver: "driver-a", Pool: "driver-pool-a",
		Device: "device-a", SliceUID: "slice-a", SliceResourceVersion: "42",
	}
	health := pd.DeviceHealthArtifact{Source: hm, Device: device, Healthy: true}
	occupancy := pd.DeviceOccupancyArtifact{Source: om, Device: device, State: "FREE"}
	hb, err := pd.DeviceHealthSigningBytes(health)
	if err != nil {
		t.Fatal(err)
	}
	ob, err := pd.DeviceOccupancySigningBytes(occupancy)
	if err != nil {
		t.Fatal(err)
	}
	digest := func(b []byte) string {
		h := sha256.Sum256(b)
		return hex.EncodeToString(h[:])
	}
	inventory := pd.InventoryClaim{Source: im, Complete: true, Devices: []pd.PhysicalGPU{{
		PhysicalUID: device.PhysicalUID, NodeUID: device.NodeUID, Driver: device.Driver, Pool: device.Pool,
		Device: device.Device, SliceUID: device.SliceUID, SliceResourceVersion: device.SliceResourceVersion,
		IslandID: "island-a", State: "FREE", WholeDevice: true, Healthy: true,
		HealthSHA256: digest(hb), OccupancySHA256: digest(ob), ConnectivitySHA256: strings.Repeat("a", 64),
	}}}
	ib, err := pd.InventorySigningBytes(inventory)
	if err != nil {
		t.Fatal(err)
	}
	aliases := pd.DeviceAliasClaim{Source: am, Complete: true, InventorySHA256: digest(ib), Aliases: []pd.DeviceAlias{{
		PhysicalUID: device.PhysicalUID, NodeUID: device.NodeUID, Driver: device.Driver, Pool: device.Pool,
		Device: device.Device, ResourceName: "nvidia.com/gpu", PluginDeviceID: "plugin-a",
	}}}
	ab, err := pd.DeviceAliasSigningBytes(aliases)
	if err != nil {
		t.Fatal(err)
	}
	authority := pd.InventoryPoolAuthority{
		Fence:    pd.InventoryRevisionFence{Scope: binding.Scope, ProviderID: binding.ProviderID, ClusterUID: binding.ClusterUID, PoolRevision: 1, TopologyRevision: 1},
		Policies: pd.InventoryPoolPolicies{Inventory: ip, Aliases: ap, Health: hp, Occupancy: op},
		Hosts: []pd.HostCoverage{{
			Tenant: binding.Scope.Tenant, Project: binding.Scope.Project, ProviderID: binding.ProviderID, ClusterUID: binding.ClusterUID,
			NodeUID: device.NodeUID, ObservedAt: now.Add(-time.Second), ExpiresAt: now.Add(10 * time.Second),
		}},
		Revision: "grant-a", ProviderVersion: 1, Registered: true, ObservedAt: now,
	}
	evidence := pd.InventoryPoolEvidence{
		Inventory: inventory, InventorySignature: ed25519.Sign(ik, ib), Aliases: aliases, AliasSignature: ed25519.Sign(ak, ab),
		DeviceStates: []pd.DeviceStateArtifacts{{Health: health, Occupancy: occupancy, HealthSignature: ed25519.Sign(hk, hb), OccupancySignature: ed25519.Sign(ok, ob)}},
	}
	return binding, authority, evidence
}

func TestComputePoolReadBoundary(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	binding, authority, evidence := poolHTTPFixture(t, now)
	for _, tc := range []struct {
		name, method, path string
		want, reads        int
	}{
		{"verified", "GET", computePoolReadPath, 200, 1},
		{"anonymous", "GET", computePoolReadPath, 401, 0},
		{"wrong project", "GET", computePoolReadPath, 403, 0},
		{"pool grant denied", "GET", computePoolReadPath, 403, 0},
		{"session revoked", "GET", computePoolReadPath, 401, 1},
		{"authority revoked", "GET", computePoolReadPath, 502, 1},
		{"invalid signature", "GET", computePoolReadPath, 502, 1},
		{"expired before response", "GET", computePoolReadPath, 502, 1},
		{"scope injection", "GET", computePoolReadPath + "?pool=other", 400, 0},
		{"mutation", "POST", computePoolReadPath, 405, 0},
		{"wrong path", "GET", "/api/v1/observations", 404, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth := &poolTestAuth{expected: binding, referenceTestAuth: referenceTestAuth{
				principal: WorkloadPrincipal{TenantID: binding.Scope.Tenant, Subject: "admin", Service: "console", ProjectIDs: []string{binding.Scope.Project}},
			}}
			switch tc.name {
			case "anonymous":
				auth.principal = WorkloadPrincipal{}
			case "wrong project":
				auth.principal.ProjectIDs = []string{"other"}
			case "pool grant denied":
				auth.deny = true
			case "session revoked":
				auth.revoke = true
			}
			resolves, reads := 0, 0
			h, err := NewComputePoolReadHandler(ComputePoolReadDependencies{
				Authenticator: auth, Authorizer: auth, Binding: binding, MaxWindow: 30 * time.Second,
				Resolve: func(_ context.Context, b pd.InventoryPoolBinding) (pd.InventoryPoolAuthority, error) {
					if b != binding {
						t.Fatal("unexpected binding")
					}
					resolves++
					a := authority
					if tc.name == "authority revoked" && resolves == 2 {
						a.Registered = false
					}
					return a, nil
				},
				ReadEvidence: func(_ context.Context, f pd.InventoryRevisionFence) (pd.InventoryPoolEvidence, error) {
					if f != authority.Fence {
						t.Fatal("unexpected revision fence")
					}
					reads++
					e := evidence
					if tc.name == "invalid signature" {
						e.InventorySignature = nil
					}
					return e, nil
				},
				Now: func() time.Time {
					if tc.name == "expired before response" {
						return now.Add(10 * time.Second)
					}
					return now
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.want || reads != tc.reads || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status=%d reads=%d body=%s", w.Code, reads, w.Body.String())
			}
			if tc.reads == 0 && resolves != 0 {
				t.Fatal("unauthorized request resolved pool authority")
			}
			body := w.Body.String()
			for _, forbidden := range []string{"physical-a", "tenant-a", "project-a", "provider-a", "inventory_digest", "signature"} {
				if strings.Contains(body, forbidden) {
					t.Fatalf("private source data exposed: %s", body)
				}
			}
			if tc.want == http.StatusOK {
				for _, expected := range []string{`"kind":"SIGNED_INVENTORY_DECLARATION_COVERAGE"`, `"declared_devices":1`, `"declared_free_on_covered_hosts":1`, `"physical_capacity_verified":false`} {
					if !strings.Contains(body, expected) {
						t.Fatalf("missing advisory view: %s", body)
					}
				}
			} else if strings.Contains(body, "declared_devices") {
				t.Fatalf("failed read exposed counts: %s", body)
			}
		})
	}
}

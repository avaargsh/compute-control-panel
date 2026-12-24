package main

import "testing"

func TestHostInventoryReactOptIn(t *testing.T) {
	c := hostInventoryConfig{Enabled: true, Pool: "pool-a", Provider: "provider-a", ClusterUID: "uid-a", ClusterScope: "cluster-a", Model: "model-a", GPU: "gpu-a", Shape: "shape-a", Fabric: "fabric-a", GrantFile: "/run/grants/host.json", PublisherUID: "61001", ReaderGID: "61002", Origin: "https://inventory.example.test", CAFile: "/run/tls/ca.pem", CertFile: "/run/tls/client.pem", KeyFile: "/run/tls/client.key"}
	if err := c.validate(false, true); err != nil {
		t.Fatalf("explicit React opt-in rejected: %v", err)
	}
	if err := c.validate(false, false); err != nil {
		t.Fatalf("API-only mode rejected: %v", err)
	}
	if c.validate(true, false) == nil || c.validate(true, true) == nil {
		t.Fatal("legacy UI accepted Host Inventory")
	}
	c.Enabled = false
	if c.validate(false, true) == nil {
		t.Fatal("implicit opt-in accepted")
	}
	c.Enabled = true
	c.Pool = ""
	if c.validate(false, true) == nil {
		t.Fatal("incomplete scope accepted")
	}
}

package main

import (
	"flag"
	"io"
	"testing"
)

func TestHostInventoryFlags(t *testing.T) {
	fs := flag.NewFlagSet("console", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c := registerHostInventoryFlags(fs)
	if *c != (hostInventoryConfig{}) || c.validate(false, false) != nil {
		t.Fatal("default must be disabled")
	}
	if err := fs.Parse([]string{"-host-inventory-enable", "-host-inventory-pool=pool-a", "-host-inventory-provider=provider-a", "-host-inventory-cluster-uid=cluster-uid-a", "-host-inventory-cluster-scope=cluster-a", "-host-inventory-model=model-a", "-host-inventory-gpu=gpu-a", "-host-inventory-shape=shape-a", "-host-inventory-fabric=fabric-a", "-host-inventory-grant-file=/run/grants/host.json", "-host-inventory-publisher-uid=61001", "-host-inventory-reader-gid=61002", "-host-inventory-origin=https://inventory.example.test:8443", "-host-inventory-ca=/run/tls/ca.pem", "-host-inventory-cert=/run/tls/client.pem", "-host-inventory-key=/run/tls/client.key"}); err != nil {
		t.Fatal(err)
	}
	if !c.Enabled || c.Pool != "pool-a" || c.validate(false, false) != nil {
		t.Fatal("valid explicit configuration rejected")
	}
	if err := c.validate(false, true); err != nil {
		t.Fatalf("explicit React Host Inventory configuration rejected: %v", err)
	}
	for _, tc := range []struct {
		name          string
		change        func(*hostInventoryConfig)
		legacy, react bool
	}{
		{"no-opt-in", func(c *hostInventoryConfig) { c.Enabled = false }, false, false},
		{"missing-pool", func(c *hostInventoryConfig) { c.Pool = "" }, false, false},
		{"relative-path", func(c *hostInventoryConfig) { c.GrantFile = "grant.json" }, false, false},
		{"unclean-path", func(c *hostInventoryConfig) { c.KeyFile = "/run/../key.pem" }, false, false},
		{"http", func(c *hostInventoryConfig) { c.Origin = "http://inventory.example.test" }, false, false},
		{"origin-path", func(c *hostInventoryConfig) { c.Origin += "/api" }, false, false},
		{"origin-query", func(c *hostInventoryConfig) { c.Origin += "?x=1" }, false, false},
		{"userinfo", func(c *hostInventoryConfig) { c.Origin = "https://user@inventory.example.test" }, false, false},
		{"root-group", func(c *hostInventoryConfig) { c.ReaderGID = "0" }, false, false},
		{"invalid-uid", func(c *hostInventoryConfig) { c.PublisherUID = "-1" }, false, false},
		{"noncanonical-uid", func(c *hostInventoryConfig) { c.PublisherUID = "061001" }, false, false},
		{"uid-overflow", func(c *hostInventoryConfig) { c.PublisherUID = "4294967296" }, false, false},
		{"missing-cert", func(c *hostInventoryConfig) { c.CertFile = "" }, false, false},
		{"reused-path", func(c *hostInventoryConfig) { c.CertFile = c.KeyFile }, false, false},
		{"legacy-ui", func(c *hostInventoryConfig) {}, true, false},
		{"both-ui-modes", func(c *hostInventoryConfig) {}, true, true},
		{"react-missing-pool", func(c *hostInventoryConfig) { c.Pool = "" }, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := *c
			tc.change(&v)
			if v.validate(tc.legacy, tc.react) == nil {
				t.Fatal("invalid config accepted")
			}
		})
	}
}

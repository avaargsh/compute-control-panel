package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestReferenceConfigExplicitOptIn(t *testing.T) {
	dir := t.TempDir()
	inventory := filepath.Join(dir, "inventory.token")
	reference := filepath.Join(dir, "reference.token")
	for _, path := range []string{inventory, reference} {
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	socket := filepath.Join(dir, "kubelet.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	base := referenceConfig{Enabled: true, NodeName: "node-a", NodeUID: "uid-a", Namespace: "project-a", Resource: "nvidia.com/gpu", TokenFile: reference, Socket: socket}
	tests := []struct {
		name   string
		mutate func(*referenceConfig)
		valid  bool
	}{
		{"enabled complete", func(c *referenceConfig) {}, true},
		{"default disabled", func(c *referenceConfig) { *c = referenceConfig{} }, true},
		{"disabled partial", func(c *referenceConfig) { c.Enabled = false }, false},
		{"missing node", func(c *referenceConfig) { c.NodeName = "" }, false},
		{"missing UID", func(c *referenceConfig) { c.NodeUID = "" }, false},
		{"missing namespace", func(c *referenceConfig) { c.Namespace = "" }, false},
		{"unknown resource", func(c *referenceConfig) { c.Resource = "other.example/gpu" }, false},
		{"same token", func(c *referenceConfig) { c.TokenFile = inventory }, false},
		{"relative socket", func(c *referenceConfig) { c.Socket = "kubelet.sock" }, false},
		{"noncanonical socket", func(c *referenceConfig) { c.Socket = dir + "/./kubelet.sock" }, false},
		{"regular file socket", func(c *referenceConfig) { c.Socket = reference }, false},
		{"missing socket", func(c *referenceConfig) { c.Socket = filepath.Join(dir, "missing.sock") }, false},
		{"whitespace scope", func(c *referenceConfig) { c.Namespace = " project-a" }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := base
			tt.mutate(&cfg)
			err := cfg.validate(inventory, []string{"nvidia.com/gpu"})
			if (err == nil) != tt.valid {
				t.Fatalf("valid=%v error=%v", tt.valid, err)
			}
		})
	}
	alias := filepath.Join(dir, "alias.token")
	if err := os.Symlink(inventory, alias); err != nil {
		t.Fatal(err)
	}
	base.TokenFile = alias
	if err := base.validate(inventory, []string{"nvidia.com/gpu"}); err == nil {
		t.Fatal("shared token symlink accepted")
	}
	hardlink := filepath.Join(dir, "hardlink.token")
	if err := os.Link(inventory, hardlink); err != nil {
		t.Fatal(err)
	}
	base.TokenFile = hardlink
	if err := base.validate(inventory, []string{"nvidia.com/gpu"}); err == nil {
		t.Fatal("shared token hardlink accepted")
	}
}

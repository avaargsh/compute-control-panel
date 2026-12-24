package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/identity"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

func nativeConfigFixture(t *testing.T) nativeBatchConfig {
	t.Helper()
	p := provider.JobPreviewPolicy{TenantID: "tenant", ProjectID: "project", ProviderID: "provider", PoolID: "pool", Image: "registry.example/pause@sha256:" + strings.Repeat("a", 64), ClassID: "cpu-batch", ClassRevision: "v1", ServiceAccount: "task", MaxCPUMilli: 1000, MaxMemoryBytes: 1 << 30, MaxDurationSeconds: 60,
		Route: provider.KueueQueueRoutePin{ClusterNamespaceUID: "anchor", Namespace: "native", NamespaceUID: "ns", LocalQueueName: "local", LocalQueueUID: "lq", ClusterQueueName: "cluster", ClusterQueueUID: "cq", FlavorName: "flavor", FlavorUID: "rf"}}
	digest, err := provider.BoundedBatchCapabilityDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	g := identity.NativeBatchGrant{Subject: "spiffe://cluster.local/ns/compute-control-panel/sa/operator", TenantID: p.TenantID, ProjectID: p.ProjectID, ProviderID: p.ProviderID, PoolID: p.PoolID, CapabilityDigest: digest}
	return nativeBatchConfig{ListenAddress: "127.0.0.1:8443", Database: "ccp", JournalLogin: "journal", DirectoryLogin: "directory", JournalDSNFile: "/path/journal", DirectoryDSNFile: "/path/directory", BindingDSNFile: "/path/binding", TrustDomain: "cluster.local", ServerCertFile: "/path/server", ServerKeyFile: "/path/key", ClientCAFile: "/path/ca", APIURL: "https://127.0.0.1:8444", APICAFile: "/path/kube-ca", RouteTokenFile: "/path/route", WriterTokenFile: "/path/writer", Grant: g, Class: p, Admission: provider.NativeBatchAdmission{Writer: "system:serviceaccount:native:writer", KueueController: "system:serviceaccount:kueue-system:kueue", JobController: "system:serviceaccount:kube-system:job-controller"}}
}
func TestNativeBatchConfigStrictAndNoListenerByDefault(t *testing.T) {
	c := nativeConfigFixture(t)
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	// Omit nil accelerator from the strictly interpreted config.
	raw = bytes.Replace(raw, []byte(`,"Accelerator":null`), nil, 1)
	f := filepath.Join(t.TempDir(), "native.json")
	if err := os.WriteFile(f, raw, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := loadNativeConfig(f)
	if err != nil || got.validate() != nil {
		t.Fatalf("valid config %v", err)
	}
	var manifest, digest bytes.Buffer
	if err := renderNativeBatchAdmission(f, &manifest); err != nil {
		t.Fatal(err)
	}
	if err := nativeBatchClassDigest(f, &digest); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(manifest.String(), "ValidatingAdmissionPolicy") || !strings.Contains(manifest.String(), c.Grant.CapabilityDigest) || strings.TrimSpace(digest.String()) != c.Grant.CapabilityDigest {
		t.Fatal("incorrect no-network manifest")
	}
	for _, bad := range []string{`{"listen_address":"127.0.0.1:1","LISTEN_ADDRESS":"0.0.0.0:1"}`, `{"class":{"PoolID":"pool","poolid":"other"}}`, `{"grant":{"Subject":null}}`, `{"unrecognized":true}`, `{}{}`} {
		if err := os.WriteFile(f, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadNativeConfig(f); err == nil {
			t.Fatalf("ambiguous configuration accepted: %s", bad)
		}
	}
	for _, change := range []func(*nativeBatchConfig){
		func(c *nativeBatchConfig) { c.ListenAddress = "0.0.0.0:8443" },
		func(c *nativeBatchConfig) { c.JournalLogin = c.DirectoryLogin },
		func(c *nativeBatchConfig) { c.Grant.CapabilityDigest = "sha256:" + strings.Repeat("b", 64) },
		func(c *nativeBatchConfig) { c.Admission.Writer = "system:serviceaccount:native:task" },
		func(c *nativeBatchConfig) { c.RouteTokenFile = c.WriterTokenFile },
	} {
		x := c
		change(&x)
		if x.validate() == nil {
			t.Fatal("unsafe startup config accepted")
		}
	}
}

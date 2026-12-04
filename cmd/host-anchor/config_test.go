package main

import (
	"strings"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	values := map[string]string{
		"CCP_HOST_ANCHOR_DATABASE_URL":   "postgres://ccp_host_crl_publisher:secret@127.0.0.1:5432/postgres?sslmode=verify-full&sslrootcert=/etc/ccp/pg-ca.pem",
		"CCP_HOST_ANCHOR_CREDENTIAL_DIR": "/etc/ccp/host-anchor",
		"CCP_HOST_ANCHOR_SCOPE":          "prod-host-crl",
		"CCP_HOST_ANCHOR_LISTEN_ADDR":    "0.0.0.0:9443",
		"CCP_HOST_ANCHOR_HEALTH_ADDR":    "127.0.0.1:9444",
	}
	lookup := func(key string) string { return values[key] }
	cfg, err := loadConfig(lookup)
	if err != nil {
		t.Fatalf("valid configuration rejected: %v", err)
	}
	if cfg.databaseURL != values["CCP_HOST_ANCHOR_DATABASE_URL"] ||
		cfg.credentialDir != values["CCP_HOST_ANCHOR_CREDENTIAL_DIR"] ||
		cfg.scope != values["CCP_HOST_ANCHOR_SCOPE"] ||
		cfg.listenAddr != values["CCP_HOST_ANCHOR_LISTEN_ADDR"] ||
		cfg.healthAddr != values["CCP_HOST_ANCHOR_HEALTH_ADDR"] {
		t.Fatal("configuration values were not preserved")
	}
	for _, tc := range []struct {
		name string
		key  string
		val  string
	}{
		{"missing-database", "CCP_HOST_ANCHOR_DATABASE_URL", ""},
		{"missing-credentials", "CCP_HOST_ANCHOR_CREDENTIAL_DIR", ""},
		{"missing-scope", "CCP_HOST_ANCHOR_SCOPE", ""},
		{"missing-listener", "CCP_HOST_ANCHOR_LISTEN_ADDR", ""},
		{"missing-health", "CCP_HOST_ANCHOR_HEALTH_ADDR", ""},
		{"keyword-dsn", "CCP_HOST_ANCHOR_DATABASE_URL", "host=localhost user=ccp_host_crl_reader"},
		{"non-postgres-dsn", "CCP_HOST_ANCHOR_DATABASE_URL", "https://user:secret@example.invalid/db"},
		{"dsn-unverified-tls", "CCP_HOST_ANCHOR_DATABASE_URL", "postgres://user:secret@127.0.0.1:5432/postgres?sslmode=require&sslrootcert=/etc/ccp/pg-ca.pem"},
		{"dsn-missing-root-ca", "CCP_HOST_ANCHOR_DATABASE_URL", "postgres://user:secret@127.0.0.1:5432/postgres?sslmode=verify-full"},
		{"dsn-relative-root-ca", "CCP_HOST_ANCHOR_DATABASE_URL", "postgres://user:secret@127.0.0.1:5432/postgres?sslmode=verify-full&sslrootcert=pg-ca.pem"},
		{"dsn-without-login", "CCP_HOST_ANCHOR_DATABASE_URL", "postgres://127.0.0.1:5432/postgres"},
		{"reader-login", "CCP_HOST_ANCHOR_DATABASE_URL", "postgres://ccp_host_crl_reader:secret@127.0.0.1:5432/postgres?sslmode=verify-full&sslrootcert=/etc/ccp/pg-ca.pem"},
		{"superuser-login", "CCP_HOST_ANCHOR_DATABASE_URL", "postgres://postgres:secret@127.0.0.1:5432/postgres?sslmode=verify-full&sslrootcert=/etc/ccp/pg-ca.pem"},
		{"relative-credentials", "CCP_HOST_ANCHOR_CREDENTIAL_DIR", "etc/ccp/host-anchor"},
		{"root-credentials", "CCP_HOST_ANCHOR_CREDENTIAL_DIR", "/"},
		{"invalid-scope", "CCP_HOST_ANCHOR_SCOPE", "../prod"},
		{"dns-listener", "CCP_HOST_ANCHOR_LISTEN_ADDR", "authority.internal:9443"},
		{"invalid-listener-port", "CCP_HOST_ANCHOR_LISTEN_ADDR", "0.0.0.0:0"},
		{"external-health", "CCP_HOST_ANCHOR_HEALTH_ADDR", "0.0.0.0:9444"},
		{"invalid-health-port", "CCP_HOST_ANCHOR_HEALTH_ADDR", "127.0.0.1:65536"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := make(map[string]string, len(values))
			for key, value := range values {
				c[key] = value
			}
			c[tc.key] = tc.val
			_, err := loadConfig(func(key string) string { return c[key] })
			if err == nil {
				t.Fatal("invalid configuration accepted")
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatal("configuration error disclosed a credential")
			}
		})
	}
}

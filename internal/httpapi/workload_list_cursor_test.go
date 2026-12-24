package httpapi

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/identity"
)

func TestWorkloadListCursor(t *testing.T) {
	now := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	principal := identity.WorkloadPrincipal{TenantID: "tenant-a", Subject: "subject-a", Service: "agent-runtime", ProjectIDs: []string{"p2", "p1"}}
	position := workloadListPosition{CreatedAt: now.Add(-time.Hour), WorkloadID: "workload-private"}
	key := bytes.Repeat([]byte{7}, 32)
	codec, err := newWorkloadListCursorCodec(key)
	if err != nil {
		t.Fatal(err)
	}
	token, err := codec.encode(principal, position, now)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("round trip and project set normalization", func(t *testing.T) {
		p := principal
		p.ProjectIDs = []string{"p1", "p2", "p1"}
		got, err := codec.decode(p, token, now.Add(time.Minute))
		if err != nil || got != position {
			t.Fatalf("decode = %+v, %v", got, err)
		}
		if principal.ProjectIDs[0] != "p2" {
			t.Fatal("mutated principal grants")
		}
	})
	t.Run("opaque and randomized", func(t *testing.T) {
		other, err := codec.encode(principal, position, now)
		if err != nil || other == token {
			t.Fatal("cursor encoding must use a fresh nonce")
		}
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(token, "v1."))
		if err != nil || bytes.Contains(raw, []byte(position.WorkloadID)) || bytes.Contains(raw, []byte(principal.TenantID)) {
			t.Fatal("cursor must not disclose plaintext identity")
		}
	})
	for _, tc := range []struct {
		name   string
		change func(*identity.WorkloadPrincipal)
	}{
		{"tenant", func(p *identity.WorkloadPrincipal) { p.TenantID = "tenant-b" }},
		{"subject", func(p *identity.WorkloadPrincipal) { p.Subject = "subject-b" }},
		{"service", func(p *identity.WorkloadPrincipal) { p.Service = "sandbox-provider" }},
		{"project removed", func(p *identity.WorkloadPrincipal) { p.ProjectIDs = []string{"p1"} }},
		{"project added", func(p *identity.WorkloadPrincipal) { p.ProjectIDs = []string{"p1", "p2", "p3"} }},
		{"no grants", func(p *identity.WorkloadPrincipal) { p.ProjectIDs = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := principal
			tc.change(&p)
			if got, err := codec.decode(p, token, now); err == nil || got != (workloadListPosition{}) {
				t.Fatal("cross-scope cursor accepted")
			}
		})
	}
	t.Run("tampered ciphertext", func(t *testing.T) {
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(token, "v1."))
		if err != nil || len(raw) == 0 {
			t.Fatal("invalid fixture token")
		}
		raw[len(raw)-1] ^= 1
		if _, err := codec.decode(principal, "v1."+base64.RawURLEncoding.EncodeToString(raw), now); err == nil {
			t.Fatal("tampered cursor accepted")
		}
	})
	for _, tc := range []struct {
		name string
		at   time.Time
	}{
		{"expired", now.Add(15 * time.Minute)},
		{"clock rollback", now.Add(-time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := codec.decode(principal, token, tc.at); err == nil {
				t.Fatal("cursor accepted outside validity window")
			}
		})
	}
	t.Run("wrong key", func(t *testing.T) {
		other, err := newWorkloadListCursorCodec(bytes.Repeat([]byte{8}, 32))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := other.decode(principal, token, now); err == nil {
			t.Fatal("cursor accepted with wrong key")
		}
	})
	t.Run("malformed and oversized tokens", func(t *testing.T) {
		for _, bad := range []string{"", "v2." + token, "v1.!!!", "v1.AA", token + "=", strings.Repeat("a", 4097)} {
			if _, err := codec.decode(principal, bad, now); err == nil {
				t.Fatalf("invalid token accepted: %.20q", bad)
			}
		}
	})
	t.Run("invalid key and position", func(t *testing.T) {
		if _, err := newWorkloadListCursorCodec(key[:16]); err == nil {
			t.Fatal("short key accepted")
		}
		for _, bad := range []workloadListPosition{{}, {CreatedAt: now, WorkloadID: "\x00"}, {CreatedAt: now.Add(time.Second), WorkloadID: "future"}} {
			if _, err := codec.encode(principal, bad, now); err == nil {
				t.Fatal("invalid position accepted")
			}
		}
	})
}

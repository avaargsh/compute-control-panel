package consoleauth

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestHostEvidenceValidation(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 2, 0, time.UTC)
	row := `{"host_id":"host-a","provider_id":"provider-a","cluster_scope":"cluster-a","node_uid":"node-a","node_resource_version":"42","lease_uid":"lease-a","lease_resource_version":"43","last_recorded_at":"2026-12-14T00:00:00Z","observed_at":"2026-12-14T00:00:01Z","expires_at":"2026-12-14T00:00:05Z"}`
	envelope := func(items string) string {
		return `{"kind":"AUTHORIZED_HOST_LIVENESS_EVIDENCE","items":[` + items + `],"expires_at":"2026-12-14T00:00:04Z","physical_gpu_verified":false}`
	}
	good := envelope(row)
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"positive", good, true},
		{"authorized empty", envelope(""), true},
		{"foreign provider", strings.Replace(good, "provider-a", "provider-b", 1), false},
		{"foreign cluster", strings.Replace(good, "cluster-a", "cluster-b", 1), false},
		{"duplicate key", strings.Replace(good, `"host_id":"host-a"`, `"host_id":"other","host_id":"host-a"`, 1), false},
		{"duplicate envelope key", strings.Replace(good, `"physical_gpu_verified":false`, `"physical_gpu_verified":true,"physical_gpu_verified":false`, 1), false},
		{"unexpected key", strings.Replace(good, `"host_id":"host-a"`, `"host_id":"host-a","secret":"x"`, 1), false},
		{"duplicate host", envelope(row + "," + strings.Replace(row, "node-a", "node-b", 1)), false},
		{"duplicate node", envelope(row + "," + strings.Replace(row, "host-a", "host-b", 1)), false},
		{"null items", strings.Replace(envelope(""), `[]`, `null`, 1), false},
		{"null physical claim", strings.Replace(good, `false`, `null`, 1), false},
		{"physical claim", strings.Replace(good, `false`, `true`, 1), false},
		{"expired empty", strings.Replace(envelope(""), "00:00:04Z", "00:00:02Z", 1), false},
		{"nanosecond remaining", strings.Replace(envelope(""), "00:00:04Z", "00:00:02.000000001Z", 1), true},
		{"future observation", strings.Replace(good, "00:00:01Z", "00:00:03Z", 1), false},
		{"record after observation", strings.Replace(good, "00:00:00Z", "00:00:02Z", 1), false},
		{"row expires too early", strings.Replace(good, "00:00:05Z", "00:00:03Z", 1), false},
		{"unbounded expiry", strings.Replace(envelope(""), "00:00:04Z", "00:01:04Z", 1), false},
		{"control character", strings.Replace(good, `"host-a"`, `"host\u0000a"`, 1), false},
		{"trailing JSON", good + `{}`, false},
		{"oversized set", envelope(strings.Repeat(row+",", 256) + row), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := validateHostInventoryEvidence([]byte(tc.body), "provider-a", "cluster-a", now)
			if tc.ok {
				if err != nil || !json.Valid(b) {
					t.Fatalf("unexpected denial: %v", err)
				}
			} else if err == nil || b != nil {
				t.Fatal("invalid evidence accepted")
			}
		})
	}
	if b, err := validateHostInventoryEvidence([]byte(good), "", "cluster-a", now); err == nil || b != nil {
		t.Fatal("missing scope accepted")
	}
	if b, err := validateHostInventoryEvidence([]byte(good), "provider-a", "cluster-a", time.Time{}); err == nil || b != nil {
		t.Fatal("missing clock accepted")
	}
}

package consoleauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var errHostInventoryEvidence = errors.New("host inventory evidence invalid")

// validateHostInventoryEvidence is a publication data check, not an authorization
// decision. The expected provider and cluster and clock must come from trusted
// server state. Tenant/project/pool authorization and session revocation must
// be checked separately, including for an empty response.
func validateHostInventoryEvidence(raw []byte, provider, cluster string, now time.Time) (json.RawMessage, error) {
	deny := func() (json.RawMessage, error) { return nil, errHostInventoryEvidence }
	if now.IsZero() || !hostEvidenceIdentity(provider, 256) || !hostEvidenceIdentity(cluster, 1024) || !utf8.Valid(raw) || len(raw) > 4<<20 {
		return deny()
	}
	envelope, ok := hostEvidenceObject(raw, "kind", "items", "expires_at", "physical_gpu_verified")
	if !ok || string(envelope["physical_gpu_verified"]) != "false" {
		return deny()
	}
	var kind string
	if json.Unmarshal(envelope["kind"], &kind) != nil || kind != "AUTHORIZED_HOST_LIVENESS_EVIDENCE" {
		return deny()
	}
	expires, ok := hostEvidenceTime(envelope["expires_at"])
	if !ok || !now.Before(expires) || expires.After(now.Add(30*time.Second)) {
		return deny()
	}
	var rows []json.RawMessage
	if json.Unmarshal(envelope["items"], &rows) != nil || rows == nil || len(rows) > 256 {
		return deny()
	}
	items := make([]map[string]string, 0, len(rows))
	hosts, nodes := map[string]bool{}, map[string]bool{}
	for _, rawRow := range rows {
		row, ok := hostEvidenceObject(rawRow, "host_id", "provider_id", "cluster_scope", "node_uid", "node_resource_version", "lease_uid", "lease_resource_version", "last_recorded_at", "observed_at", "expires_at")
		if !ok {
			return deny()
		}
		item := make(map[string]string, len(row))
		for key, max := range map[string]int{"host_id": 256, "provider_id": 256, "cluster_scope": 1024, "node_uid": 256, "node_resource_version": 1024, "lease_uid": 1024, "lease_resource_version": 1024} {
			var value string
			if json.Unmarshal(row[key], &value) != nil || !hostEvidenceIdentity(value, max) {
				return deny()
			}
			item[key] = value
		}
		if item["provider_id"] != provider || item["cluster_scope"] != cluster || hosts[item["host_id"]] || nodes[item["node_uid"]] {
			return deny()
		}
		recorded, rOK := hostEvidenceTime(row["last_recorded_at"])
		observed, oOK := hostEvidenceTime(row["observed_at"])
		deadline, dOK := hostEvidenceTime(row["expires_at"])
		if !rOK || !oOK || !dOK || recorded.After(observed) || observed.After(now) || !observed.Before(deadline) || expires.After(deadline) {
			return deny()
		}
		item["last_recorded_at"] = recorded.Format(time.RFC3339Nano)
		item["observed_at"] = observed.Format(time.RFC3339Nano)
		item["expires_at"] = deadline.Format(time.RFC3339Nano)
		hosts[item["host_id"]], nodes[item["node_uid"]] = true, true
		items = append(items, item)
	}
	// Reconstruct the allowlisted projection; never forward upstream raw JSON.
	body, err := json.Marshal(struct {
		Kind                string              `json:"kind"`
		Items               []map[string]string `json:"items"`
		ExpiresAt           string              `json:"expires_at"`
		PhysicalGPUVerified bool                `json:"physical_gpu_verified"`
	}{kind, items, expires.Format(time.RFC3339Nano), false})
	if err != nil {
		return deny()
	}
	return body, nil
}

// Decoder.Token detects duplicate keys that normal Unmarshal silently overwrites.
func hostEvidenceObject(raw []byte, keys ...string) (map[string]json.RawMessage, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, false
	}
	out := make(map[string]json.RawMessage, len(keys))
	allowed := make(map[string]bool, len(keys))
	for _, key := range keys {
		allowed[key] = true
	}
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		if err != nil || !ok || !allowed[key] {
			return nil, false
		}
		if _, duplicate := out[key]; duplicate {
			return nil, false
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, false
		}
		out[key] = value
	}
	tok, err = d.Token()
	if err != nil || tok != json.Delim('}') || len(out) != len(keys) {
		return nil, false
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, false
	}
	return out, true
}

func hostEvidenceIdentity(s string, max int) bool {
	if s == "" || len(s) > max || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return false
		}
	}
	return true
}

func hostEvidenceTime(raw json.RawMessage) (time.Time, bool) {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	// The Go producer emits canonical RFC3339Nano, including its precision.
	return t, err == nil && !t.IsZero() && t.Format(time.RFC3339Nano) == s
}

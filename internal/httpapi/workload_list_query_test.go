package httpapi

import (
	"strings"
	"testing"
)

func TestWorkloadListQuery(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		limit     int
		cursor    string
		invalid   bool
	}{
		{name: "default", limit: 20},
		{name: "minimum", raw: "limit=1", limit: 1},
		{name: "maximum", raw: "limit=100", limit: 100},
		{name: "opaque cursor", raw: "limit=50&cursor=abc_DEF-123", limit: 50, cursor: "abc_DEF-123"},
		{name: "zero", raw: "limit=0", invalid: true},
		{name: "above maximum", raw: "limit=101", invalid: true},
		{name: "negative", raw: "limit=-1", invalid: true},
		{name: "overflow", raw: "limit=99999999999999999999999999999", invalid: true},
		{name: "empty limit", raw: "limit=", invalid: true},
		{name: "duplicate limit", raw: "limit=1&limit=2", invalid: true},
		{name: "duplicate cursor", raw: "cursor=a&cursor=b", invalid: true},
		{name: "empty cursor", raw: "cursor=", invalid: true},
		{name: "malformed escape", raw: "cursor=%ZZ", invalid: true},
		{name: "tenant injection", raw: "tenant_id=foreign", invalid: true},
		{name: "project injection", raw: "project_id=foreign", invalid: true},
		{name: "unknown parameter", raw: "offset=10", invalid: true},
		{name: "noncanonical limit", raw: "limit=01", invalid: true},
		{name: "encoded whitespace", raw: "limit=%2020", invalid: true},
		{name: "cursor whitespace", raw: "cursor=a%20b", invalid: true},
		{name: "cursor control", raw: "cursor=a%00b", invalid: true},
		{name: "invalid utf8", raw: "cursor=%FF", invalid: true},
		{name: "cursor length limit", raw: "cursor=" + strings.Repeat("a", 4096), limit: 20, cursor: strings.Repeat("a", 4096)},
		{name: "oversized cursor", raw: "cursor=" + strings.Repeat("a", 4097), invalid: true},
		{name: "oversized raw query", raw: strings.Repeat("&", 8193), invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseWorkloadListQuery(tc.raw)
			if tc.invalid {
				if err == nil {
					t.Fatalf("invalid query accepted: %+v", got)
				}
				if got != (workloadListQuery{}) {
					t.Fatalf("partial query returned: %+v", got)
				}
				return
			}
			if err != nil || got.Limit != tc.limit || got.Cursor != tc.cursor {
				t.Fatalf("got %+v, %v; want limit=%d cursor=%q", got, err, tc.limit, tc.cursor)
			}
		})
	}
}

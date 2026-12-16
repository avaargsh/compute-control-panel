package httpapi

import (
	"reflect"
	"strings"
	"testing"
)

func TestEffectiveWorkloadListPrincipal(t *testing.T) {
	base := WorkloadPrincipal{TenantID: "t1", Subject: "subject", Service: "agent-runtime", ProjectIDs: []string{"p2", "p1", "p2"}}
	t.Run("canonical subset without mutating input", func(t *testing.T) {
		projects := []string{"p2", "p1", "p2"}
		got, err := effectiveWorkloadListPrincipal(base, projects)
		if err != nil || !reflect.DeepEqual(got.ProjectIDs, []string{"p1", "p2"}) || got.TenantID != base.TenantID || got.Subject != base.Subject || got.Service != base.Service {
			t.Fatalf("unexpected scope: %+v %v", got, err)
		}
		got.ProjectIDs[0] = "changed"
		if !reflect.DeepEqual(base.ProjectIDs, []string{"p2", "p1", "p2"}) || !reflect.DeepEqual(projects, []string{"p2", "p1", "p2"}) {
			t.Fatal("mutated input grants")
		}
	})
	t.Run("narrowed scope", func(t *testing.T) {
		got, err := effectiveWorkloadListPrincipal(base, []string{"p2"})
		if err != nil || !reflect.DeepEqual(got.ProjectIDs, []string{"p2"}) {
			t.Fatalf("unexpected scope: %+v %v", got, err)
		}
	})
	for _, tc := range []struct {
		name     string
		projects []string
	}{
		{"no effective grants", nil},
		{"foreign project", []string{"p1", "p3"}},
		{"empty project", []string{""}},
		{"whitespace", []string{" p1"}},
		{"control", []string{"p1\n"}},
		{"invalid UTF8", []string{string([]byte{255})}},
		{"oversized", []string{strings.Repeat("x", 2049)}},
		{"too many raw entries", make([]string, 257)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := effectiveWorkloadListPrincipal(base, tc.projects)
			if err == nil || !reflect.DeepEqual(got, WorkloadPrincipal{}) {
				t.Fatalf("not fail closed: %+v %v", got, err)
			}
		})
	}
	t.Run("invalid identity", func(t *testing.T) {
		p := base
		p.Subject = ""
		if _, err := effectiveWorkloadListPrincipal(p, []string{"p1"}); err == nil {
			t.Fatal("accepted invalid identity")
		}
	})
	t.Run("malformed directory grant", func(t *testing.T) {
		p := base
		p.ProjectIDs = []string{"p1", "bad\n"}
		if _, err := effectiveWorkloadListPrincipal(p, []string{"p1"}); err == nil {
			t.Fatal("accepted malformed directory grant")
		}
	})
}

//go:build linux

package consoleauth

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/httpapi"
)

func TestHostInventoryUserGrantFile(t *testing.T) {
	binding := pd.InventoryPoolBinding{Scope: pd.Scope{Tenant: "tenant-a", Project: "project-a", Pool: "pool-a", Model: "model-a", GPU: "gpu-a", Shape: "shape-a", Fabric: "fabric-a"}, ProviderID: "provider-a", ClusterUID: "cluster-uid-a"}
	principal := httpapi.WorkloadPrincipal{TenantID: "tenant-a", Subject: "ccp-console-admin:admin", Service: "console", ProjectIDs: []string{"project-a"}}
	now := time.Date(2026, 12, 14, 0, 0, 2, 0, time.UTC)
	grant := pd.PoolGrantSnapshot{GrantID: "user-grant-a", ClusterScope: "cluster-a", Subject: principal.Subject, Service: principal.Service, ProjectVersion: 1, PoolVersion: 1, ProviderVersion: 1, Fence: pd.InventoryRevisionFence{Scope: binding.Scope, ProviderID: binding.ProviderID, ClusterUID: binding.ClusterUID, PoolRevision: 1, TopologyRevision: 1}, ObservedAt: now, ExpiresAt: now.Add(10*time.Second)}
	for _, name := range []string{"positive", "revoked", "replaced", "expired", "future", "long-window", "stale", "wrong-project", "wrong-pool", "wrong-cluster-uid", "wrong-cluster-scope", "wrong-subject", "service-subject", "multiple-projects", "wrong-owner", "public-mode", "symlink", "malformed", "duplicate", "unknown-field", "oversize", "cancelled"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "grant.json")
			uid, gid := uint32(os.Geteuid()), uint32(os.Getegid())
			g, p, b := grant, principal, binding
			switch name {
			case "expired":
				g.ObservedAt, g.ExpiresAt = now.Add(-time.Second), now
			case "future":
				g.ObservedAt = now.Add(time.Second)
			case "long-window":
				g.ExpiresAt = now.Add(time.Minute)
			case "stale":
				g.ObservedAt, g.ExpiresAt = now.Add(-30*time.Second), now
			case "wrong-project":
				p.ProjectIDs = []string{"project-b"}
			case "wrong-pool":
				b.Scope.Pool = "pool-b"
			case "wrong-cluster-uid":
				g.Fence.ClusterUID = "cluster-uid-b"
			case "wrong-cluster-scope":
				g.ClusterScope = "cluster-b"
			case "wrong-subject":
				p.Subject = "ccp-console-admin:other"
			case "service-subject":
				p.Subject = "spiffe://fixture/reader"
				g.Subject, g.Service, p.Service = p.Subject, "reader", "reader"
			case "multiple-projects":
				p.ProjectIDs = []string{"project-a", "project-b"}
			case "wrong-owner":
				uid ^= 1
			}
			write := func(snapshot pd.PoolGrantSnapshot) {
				t.Helper()
				raw, err := json.Marshal(hostInventoryUserGrantDocument{Kind: "CCP_HOST_INVENTORY_USER_GRANT_V1", Grant: snapshot})
				if err != nil {
					t.Fatal(err)
				}
				switch name {
				case "malformed":
					raw = []byte("{")
				case "duplicate":
					raw = []byte(strings.Replace(string(raw), `"kind":`, `"kind":"CCP_HOST_INVENTORY_USER_GRANT_V1","kind":`, 1))
				case "unknown-field":
					raw = []byte(strings.Replace(string(raw), "{", `{"unexpected":true,`, 1))
				case "oversize":
					raw = make([]byte, (64<<10)+1)
				}
				tmp := path + ".new"
				if err := os.WriteFile(tmp, raw, 0640); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(tmp, 0640); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(tmp, path); err != nil {
					t.Fatal(err)
				}
			}
			write(g)
			if name == "public-mode" {
				if err := os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
			}
			if name == "symlink" {
				if err := os.Rename(path, path+".real"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path+".real", path); err != nil {
					t.Fatal(err)
				}
			}
			// Same-process fixtures exercise parsing and file checks only; the
			// deployment constructor must reject this non-independent publisher.
			if _, err := newHostInventoryUserGrantFile(path, uint32(os.Geteuid()), gid, binding, "cluster-a", func() time.Time { return now }); err == nil {
				t.Fatal("same-UID publisher accepted")
			}
			source := &hostInventoryUserGrantFile{path: path, publisherUID: uid, readerGID: gid, binding: binding, clusterScope: "cluster-a", now: func() time.Time { return now }}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if name == "cancelled" {
				cancel()
			}
			got, err := source.read(ctx, p, b)
			switch name {
			case "positive", "revoked", "replaced":
				if err != nil || got != grant {
					t.Fatal("exact provisioned user grant unavailable")
				}
				if name == "revoked" {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
					if next, err := source.read(ctx, p, b); err == nil || next != (pd.PoolGrantSnapshot{}) {
						t.Fatal("removed grant remained authorized")
					}
				}
				if name == "replaced" {
					g.GrantID = "user-grant-b"
					write(g)
					next, err := source.read(ctx, p, b)
					if err != nil || next != g || got.SameGrant(next) {
						t.Fatal("atomic replacement did not invalidate previous grant")
					}
				}
			default:
				if err == nil || got != (pd.PoolGrantSnapshot{}) {
					t.Fatal("invalid grant accepted")
				}
			}
		})
	}
}

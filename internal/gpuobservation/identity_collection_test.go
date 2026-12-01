package gpuobservation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

type listFunc func(context.Context) (*PodResourcesResponse, error)

func (f listFunc) List(c context.Context) (*PodResourcesResponse, error) { return f(c) }

func TestCollectScopedIdentity(t *testing.T) {
	for _, tc := range []string{"stable", "stable paginated", "foreign assignment", "after API denied", "pod replaced", "node replaced", "node deleting", "other namespace", "page revision drift", "page loop", "API denied", "invalid scope", "canceled"} {
		t.Run(tc, func(t *testing.T) {
			calls := 0
			nodeReads := 0
			podReads := 0
			rpc := 0
			read := func(ctx context.Context, path string, out any) error {
				calls++
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("missing deadline")
				}
				u, e := url.Parse(path)
				if e != nil {
					return e
				}
				var body string
				switch u.Path {
				case "/api/v1/nodes/node":
					nodeReads++
					uid := "node-uid"
					deletion := ""
					if tc == "node replaced" && nodeReads == 2 {
						uid = "new"
					}
					if tc == "node deleting" {
						deletion = `,"deletionTimestamp":"2026-12-01T00:00:00Z"`
					}
					body = fmt.Sprintf(`{"apiVersion":"v1","kind":"Node","metadata":{"name":"node","uid":%q,"resourceVersion":"n/1"%s}}`, uid, deletion)
				case "/api/v1/namespaces/ns/pods":
					podReads++
					if u.Query().Get("fieldSelector") != "spec.nodeName=node" || u.Query().Get("limit") != "100" {
						t.Fatalf("incorrect list %s", path)
					}
					if tc == "API denied" || (tc == "after API denied" && podReads == 2) {
						return errors.New("denied")
					}
					uid := "p-uid"
					ns := "ns"
					rv := "l/1"
					token := ""
					items := ""
					if tc == "pod replaced" && podReads == 2 {
						uid = "new"
					}
					if tc == "other namespace" {
						ns = "other"
					}
					if tc == "stable paginated" {
						if u.Query().Get("continue") == "" {
							token = "next"
							items = `{"metadata":{"namespace":"ns","name":"p","uid":"p-uid","resourceVersion":"p/1"},"spec":{"nodeName":"node"}}`
						} else if u.Query().Get("continue") != "next" {
							t.Fatal("bad continuation")
						}
					} else if tc == "page revision drift" || tc == "page loop" {
						token = "next"
						if podReads == 2 && tc == "page revision drift" {
							rv = "l/2"
						}
						if podReads == 1 {
							items = `{"metadata":{"namespace":"ns","name":"p","uid":"p-uid","resourceVersion":"p/1"},"spec":{"nodeName":"node"}}`
						}
					} else {
						items = fmt.Sprintf(`{"metadata":{"namespace":%q,"name":"p","uid":%q,"resourceVersion":"p/1"},"spec":{"nodeName":"node"}}`, ns, uid)
					}
					body = fmt.Sprintf(`{"apiVersion":"v1","kind":"PodList","metadata":{"resourceVersion":%q,"continue":%q},"items":[%s]}`, rv, token, items)
				default:
					t.Fatalf("unexpected read %s", path)
				}
				return json.Unmarshal([]byte(body), out)
			}
			reader := listFunc(func(ctx context.Context) (*PodResourcesResponse, error) {
				rpc++
				if nodeReads != 1 || (tc == "stable paginated" && podReads != 2) || (tc != "stable paginated" && podReads != 1) {
					t.Fatal("RPC outside before/after bracket")
				}
				ownerNS := "ns"
				if tc == "foreign assignment" {
					ownerNS = "other"
				}
				return &PodResourcesResponse{Pods: []PodResources{{Namespace: ownerNS, Name: "p", Containers: []ContainerResources{{Name: "worker", Devices: []PluginDeviceGroup{{ResourceName: "nvidia.com/gpu", DeviceIDs: []string{"opaque"}}}}}}}}, nil
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ns := "ns"
			if tc == "invalid scope" {
				ns = "../other"
			}
			if tc == "canceled" {
				cancel()
			}
			got, err := CollectScopedIdentity(ctx, read, reader, "node", "node-uid", ns, 5*time.Second)
			if tc == "foreign assignment" {
				if err != nil || got.Namespace != "ns" || len(got.Pods) != 0 || len(got.Snapshot.PluginAssignments) != 0 || len(got.Snapshot.ClaimReferences) != 0 {
					t.Fatalf("foreign scope leaked: %+v %v", got, err)
				}
				return
			}
			if tc == "stable" || tc == "stable paginated" {
				expectedReads := 2
				if tc == "stable paginated" {
					expectedReads = 4
				}
				if err != nil || len(got.Pods) != 1 || got.Pods[0].UID != "p-uid" || rpc != 1 || nodeReads != 2 || podReads != expectedReads || len(got.Snapshot.PluginAssignments) != 1 {
					t.Fatalf("got=%+v err=%v calls=%d", got, err, calls)
				}
				return
			}
			if err == nil || len(got.Pods) != 0 || len(got.Snapshot.PluginAssignments) != 0 {
				t.Fatalf("partial/invalid result accepted: %+v %v", got, err)
			}
			if (tc == "invalid scope" || tc == "canceled") && calls != 0 {
				t.Fatal("invalid request performed API call")
			}
			if strings.HasPrefix(tc, "page") && rpc != 0 {
				t.Fatal("invalid list reached kubelet")
			}
		})
	}
}

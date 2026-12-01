package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

type scopedIdentityListFunc func(context.Context) (*gpuobservation.PodResourcesResponse, error)

func (f scopedIdentityListFunc) List(ctx context.Context) (*gpuobservation.PodResourcesResponse, error) {
	return f(ctx)
}

func TestScopedPodResourcesUsesExistingKubernetesReader(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("not GET")
			w.WriteHeader(405)
			return
		}
		switch r.URL.Path {
		case "/api/v1/nodes/node":
			fmt.Fprint(w, `{"apiVersion":"v1","kind":"Node","metadata":{"name":"node","uid":"node-uid","resourceVersion":"n/1"}}`)
		case "/api/v1/namespaces/ns/pods":
			if r.URL.Query().Get("fieldSelector") != "spec.nodeName=node" {
				t.Error("missing node selector")
				w.WriteHeader(400)
				return
			}
			fmt.Fprint(w, `{"apiVersion":"v1","kind":"PodList","metadata":{"resourceVersion":"l/1"},"items":[{"metadata":{"name":"p","namespace":"ns","uid":"p-uid","resourceVersion":"p/1"},"spec":{"nodeName":"node"}}]}`)
		default:
			w.WriteHeader(403)
		}
	}))
	defer srv.Close()
	client := srv.Client()
	client.Timeout = 2 * time.Second
	r, err := NewKubernetesObservationReader(srv.URL, client)
	if err != nil {
		t.Fatal(err)
	}
	list := scopedIdentityListFunc(func(context.Context) (*gpuobservation.PodResourcesResponse, error) {
		return &gpuobservation.PodResourcesResponse{Pods: []gpuobservation.PodResources{{Namespace: "ns", Name: "p", Containers: []gpuobservation.ContainerResources{{Name: "worker", Devices: []gpuobservation.PluginDeviceGroup{{ResourceName: "nvidia.com/gpu", DeviceIDs: []string{"opaque"}}}}}}}}, nil
	})
	got, err := r.CollectScopedPodResources(context.Background(), list, "node", "node-uid", "ns", 5*time.Second)
	if err != nil || len(got.Pods) != 1 || got.Pods[0].UID != "p-uid" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

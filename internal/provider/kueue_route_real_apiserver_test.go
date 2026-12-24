package provider

import (
	"context"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"
)

// This opt-in integration test uses real disposable kube-apiserver/etcd and
// upstream Kueue CRDs with a restricted actual ServiceAccount token. It does
// not create tasks, run a Kueue controller, start kubelet or verify admission.
func TestResourceFlavorRouteRealAPIServer(t *testing.T) {
	endpoint := os.Getenv("CCP_REAL_ROUTE_API")
	if endpoint == "" {
		t.Skip("requires disposable Kubernetes API server")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() != "127.0.0.1" {
		t.Fatal("only disposable loopback TLS API server is supported")
	}
	reader, err := NewServiceAccountKueueV1Beta2QueueCandidate(endpoint, os.Getenv("CCP_REAL_ROUTE_CA"), os.Getenv("CCP_REAL_ROUTE_TOKEN"))
	if err != nil {
		t.Fatal(err)
	}
	pin := KueueQueueRoutePin{
		ClusterNamespaceUID: os.Getenv("CCP_REAL_ROUTE_ANCHOR"),
		Namespace:           "ccp-route-test", NamespaceUID: os.Getenv("CCP_REAL_ROUTE_NS"),
		LocalQueueName: "ccp-route-lq", LocalQueueUID: os.Getenv("CCP_REAL_ROUTE_LQ"),
		ClusterQueueName: "ccp-route-cq", ClusterQueueUID: os.Getenv("CCP_REAL_ROUTE_CQ"),
		FlavorName: "ccp-route-flavor", FlavorUID: os.Getenv("CCP_REAL_ROUTE_FLAVOR"),
	}
	if !pin.valid() {
		t.Fatal("independently recorded pin required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	got, err := reader.ReadRouteCandidate(ctx, pin)
	switch os.Getenv("CCP_REAL_ROUTE_EXPECT") {
	case "pass":
		if err != nil || got.ResourceFlavor.UID != pin.FlavorUID ||
			got.ClusterQueue.UID != pin.ClusterQueueUID || got.LocalQueue.UID != pin.LocalQueueUID ||
			got.Namespace.UID != pin.NamespaceUID || got.ClusterAnchor.UID != pin.ClusterNamespaceUID {
			t.Fatalf("real API exact route failed: %+v, %v", got, err)
		}
	case "deny":
		if !errors.Is(err, ErrInvalidKueueObservation) || got != (KueueQueueRouteObservation{}) {
			t.Fatalf("policy mismatch accepted: %+v %v", got, err)
		}
	default:
		t.Fatal("expected explicit pass or deny")
	}
	t.Log("real kube-apiserver + etcd + upstream CRDs + restricted SA; no Kueue controllers/GPU admission")
}

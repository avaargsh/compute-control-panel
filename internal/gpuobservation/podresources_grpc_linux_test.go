package gpuobservation

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	podresourcesv1 "k8s.io/kubelet/pkg/apis/podresources/v1"
)

type testPodResourcesServer struct {
	podresourcesv1.UnimplementedPodResourcesListerServer
	list func(context.Context) (*podresourcesv1.ListPodResourcesResponse, error)
}

func (s testPodResourcesServer) List(ctx context.Context, _ *podresourcesv1.ListPodResourcesRequest) (*podresourcesv1.ListPodResourcesResponse, error) {
	return s.list(ctx)
}

func podResourcesTestPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ccp-pr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "k.sock")
}

func startPodResourcesTestServer(t *testing.T, path string, service testPodResourcesServer) func() {
	t.Helper()
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	podresourcesv1.RegisterPodResourcesListerServer(server, service)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Serve(listener)
	}()
	stop := func() {
		server.Stop()
		_ = listener.Close()
		<-done
	}
	t.Cleanup(stop)
	return stop
}

func podResourcesWireFixture() *podresourcesv1.ListPodResourcesResponse {
	devices := []*podresourcesv1.ContainerDevices{{ResourceName: "vendor.example/gpu", DeviceIds: []string{"uuid-format-not-assumed:01"}}}
	claim := &podresourcesv1.DynamicResource{ClaimNamespace: "claims", ClaimName: "work", ClaimResources: []*podresourcesv1.ClaimResource{{DriverName: "gpu.example", PoolName: "p", DeviceName: "device"}}}
	return &podresourcesv1.ListPodResourcesResponse{PodResources: []*podresourcesv1.PodResources{
		{Namespace: "ns", Name: "app", Containers: []*podresourcesv1.ContainerResources{
			{Name: "primary", Devices: devices, DynamicResources: []*podresourcesv1.DynamicResource{claim, claim}},
			{Name: "secondary", Devices: devices},
		}},
	}}
}

func TestPodResourcesGRPCProjection(t *testing.T) {
	path := podResourcesTestPath(t)
	startPodResourcesTestServer(t, path, testPodResourcesServer{list: func(context.Context) (*podresourcesv1.ListPodResourcesResponse, error) {
		return podResourcesWireFixture(), nil
	}})
	reader := NewPodResourcesGRPCReader(path, uint32(os.Geteuid()))
	got, err := CollectPodResources(context.Background(), reader)
	if err != nil || len(got.PluginAssignments) != 2 || len(got.ClaimReferences) != 1 {
		t.Fatalf("snapshot=%+v err=%v", got, err)
	}
	if got.PluginAssignments[0] != (PluginAssignment{Namespace: "ns", Pod: "app", Container: "primary", ResourceName: "vendor.example/gpu", DeviceID: "uuid-format-not-assumed:01"}) ||
		got.PluginAssignments[1].Container != "secondary" || got.PluginAssignments[1].DeviceID != got.PluginAssignments[0].DeviceID ||
		got.ClaimReferences[0] != (ClaimAssignment{Namespace: "ns", Pod: "app", Container: "primary", ClaimNamespace: "claims", ClaimName: "work"}) {
		t.Fatalf("projection lost ownership or opaque identifiers: %+v", got)
	}
	if result, err := NewPodResourcesGRPCReader(path, uint32(os.Geteuid())^1).List(context.Background()); status.Code(err) != codes.Unavailable || result != nil {
		t.Fatalf("wrong UID: result=%+v err=%v", result, err)
	}
}

func TestPodResourcesGRPCEmptyAndRecreatedSocket(t *testing.T) {
	path := podResourcesTestPath(t)
	reader := NewPodResourcesGRPCReader(path, uint32(os.Geteuid()))
	stop := startPodResourcesTestServer(t, path, testPodResourcesServer{list: func(context.Context) (*podresourcesv1.ListPodResourcesResponse, error) {
		return &podresourcesv1.ListPodResourcesResponse{}, nil
	}})
	got, err := CollectPodResources(context.Background(), reader)
	if err != nil || len(got.PluginAssignments) != 0 || len(got.ClaimReferences) != 0 || got.StartedAt.IsZero() {
		t.Fatalf("valid empty response: snapshot=%+v err=%v", got, err)
	}
	stop()
	if response, err := reader.List(context.Background()); status.Code(err) != codes.Unavailable || response != nil {
		t.Fatalf("stopped socket: response=%+v err=%v", response, err)
	}
	startPodResourcesTestServer(t, path, testPodResourcesServer{list: func(context.Context) (*podresourcesv1.ListPodResourcesResponse, error) {
		return podResourcesWireFixture(), nil
	}})
	if got, err = CollectPodResources(context.Background(), reader); err != nil || len(got.PluginAssignments) != 2 {
		t.Fatalf("recreated socket: snapshot=%+v err=%v", got, err)
	}
}

func TestPodResourcesGRPCDeadlineAndCancellation(t *testing.T) {
	path := podResourcesTestPath(t)
	called := make(chan struct{}, 1)
	startPodResourcesTestServer(t, path, testPodResourcesServer{list: func(ctx context.Context) (*podresourcesv1.ListPodResourcesResponse, error) {
		called <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	reader := NewPodResourcesGRPCReader(path, uint32(os.Geteuid()))
	deadline, stop := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer stop()
	if result, err := reader.List(deadline); !errors.Is(err, context.DeadlineExceeded) || result != nil {
		t.Fatalf("deadline: response=%+v err=%v", result, err)
	}
	select {
	case <-called:
	case <-time.After(time.Second):
		t.Fatal("deadline did not exercise server RPC")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := reader.List(ctx); done <- err }()
	select {
	case <-called:
		cancel()
	case <-time.After(time.Second):
		cancel()
		t.Fatal("server did not receive cancellable RPC")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation error=%v", err)
	}
}

func TestPodResourcesGRPCRejectsExcessDecodeAndDuplicateAssignments(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*podresourcesv1.ListPodResourcesResponse)
		want  codes.Code
	}{
		{"oversize", func(r *podresourcesv1.ListPodResourcesResponse) {
			r.PodResources[0].Containers[0].Devices[0].DeviceIds = []string{strings.Repeat("a", maxPodResourcesRecvBytes+1)}
		}, codes.ResourceExhausted},
		{"duplicate", func(r *podresourcesv1.ListPodResourcesResponse) {
			r.PodResources[0].Containers[0].Devices[0].DeviceIds = []string{"same", "same"}
		}, codes.Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := podResourcesTestPath(t)
			startPodResourcesTestServer(t, path, testPodResourcesServer{list: func(context.Context) (*podresourcesv1.ListPodResourcesResponse, error) {
				r := podResourcesWireFixture()
				tc.alter(r)
				return r, nil
			}})
			got, err := CollectPodResources(context.Background(), NewPodResourcesGRPCReader(path, uint32(os.Geteuid())))
			if err == nil || status.Code(err) != tc.want || !got.StartedAt.IsZero() || len(got.PluginAssignments) != 0 {
				t.Fatalf("invalid result: snapshot=%+v err=%v code=%v", got, err, status.Code(err))
			}
		})
	}
}

func TestProjectPodResourcesV1RealProtobufRoundTrip(t *testing.T) {
	data, err := proto.Marshal(podResourcesWireFixture())
	if err != nil {
		t.Fatal(err)
	}
	var wire podresourcesv1.ListPodResourcesResponse
	if err := proto.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	projected, err := projectPodResourcesV1(&wire)
	if err != nil {
		t.Fatal(err)
	}
	// Ensure the projection retained independent opaque IDs through the wire.
	wire.PodResources[0].Containers[0].Devices[0].DeviceIds[0] = "changed"
	snapshot, err := NormalizePodResources(projected)
	if err != nil || len(snapshot.PluginAssignments) != 2 || len(snapshot.ClaimReferences) != 1 ||
		snapshot.PluginAssignments[0].DeviceID != "uuid-format-not-assumed:01" {
		t.Fatalf("snapshot=%+v err=%v", snapshot, err)
	}
}

func TestProjectPodResourcesV1RejectsMissingOrTooManyRecords(t *testing.T) {
	for _, tt := range []struct {
		wire *podresourcesv1.ListPodResourcesResponse
		code codes.Code
	}{
		{nil, codes.DataLoss},
		{&podresourcesv1.ListPodResourcesResponse{PodResources: []*podresourcesv1.PodResources{nil}}, codes.DataLoss},
		{&podresourcesv1.ListPodResourcesResponse{PodResources: make([]*podresourcesv1.PodResources, maxPodResourceRecords+1)}, codes.ResourceExhausted},
	} {
		if got, err := projectPodResourcesV1(tt.wire); got != nil || status.Code(err) != tt.code {
			t.Fatalf("projection=%+v error=%v, want %v", got, err, tt.code)
		}
	}
}

func TestPodResourcesGRPCPreCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := NewPodResourcesGRPCReader("/not-a-socket", uint32(os.Geteuid())).List(ctx)
	if got != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("response=%+v err=%v", got, err)
	}
}

func TestPodResourcesListErrorPreservesStatusBeforeContextTimer(t *testing.T) {
	ctx := context.Background() // The gRPC status can arrive before ctx.Err() changes.
	for _, tt := range []struct {
		code  codes.Code
		cause error
	}{
		{codes.DeadlineExceeded, context.DeadlineExceeded},
		{codes.Canceled, context.Canceled},
		{codes.Unavailable, nil},
		{codes.ResourceExhausted, nil},
	} {
		err := podResourcesListError(ctx, status.Error(tt.code, "gRPC transport result"))
		if status.Code(err) != tt.code {
			t.Fatalf("status %v converted to %v", tt.code, err)
		}
		if tt.cause != nil && !errors.Is(err, tt.cause) {
			t.Fatalf("status %v does not preserve %v: %v", tt.code, tt.cause, err)
		}
	}
}

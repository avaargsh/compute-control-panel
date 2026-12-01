package gpuobservation

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	podresourcesv1 "k8s.io/kubelet/pkg/apis/podresources/v1"
)

const maxPodResourcesRecvBytes = 4 << 20

// PodResourcesGRPCReader is a read-only Linux PodResources v1 List client.
// Each call opens a peer-checked Unix connection and closes it before returning.
// A subsequent observation rechecks a recreated socket rather than trusting a
// stale connection. Neither the socket nor a response establishes Node identity.
type PodResourcesGRPCReader struct {
	path        string
	expectedUID uint32
}

var _ PodResourcesReader = (*PodResourcesGRPCReader)(nil)

// NewPodResourcesGRPCReader uses deployment-controlled socket path and peer UID.
// It does not connect until List and never uses a TCP or plain-file fallback.
func NewPodResourcesGRPCReader(path string, expectedUID uint32) *PodResourcesGRPCReader {
	return &PodResourcesGRPCReader{path: path, expectedUID: expectedUID}
}

func (r *PodResourcesGRPCReader) List(ctx context.Context) (*PodResourcesResponse, error) {
	if r == nil {
		return nil, errors.New("missing PodResources gRPC reader")
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// The only dial path checks Linux kernel peer credentials. TLS is not used
	// on the local kubelet socket; proxy, DNS, and service retry config are off.
	conn, err := grpc.NewClient("passthrough:///kubelet-podresources",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(dialCtx context.Context, _ string) (net.Conn, error) {
			return DialPodResourcesSocket(dialCtx, r.path, r.expectedUID)
		}),
		grpc.WithNoProxy(), grpc.WithDisableServiceConfig(), grpc.WithDisableRetry(),
		grpc.WithMaxHeaderListSize(32<<10),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxPodResourcesRecvBytes),
			grpc.MaxCallSendMsgSize(1024)),
	)
	if err != nil {
		return nil, fmt.Errorf("create PodResources v1 client: %w", err)
	}
	defer conn.Close()

	wire, err := podresourcesv1.NewPodResourcesListerClient(conn).List(ctx, &podresourcesv1.ListPodResourcesRequest{})
	if err := podResourcesListError(ctx, err); err != nil {
		return nil, err
	}
	out, err := projectPodResourcesV1(wire)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return out, err
}

func podResourcesListError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		return nil
	}
	// The server/transport can report cancellation before the local timer
	// updates ctx.Err(). Retain both the gRPC status and the Go context cause.
	switch status.Code(err) {
	case codes.DeadlineExceeded:
		err = errors.Join(err, context.DeadlineExceeded)
	case codes.Canceled:
		err = errors.Join(err, context.Canceled)
	}
	return fmt.Errorf("PodResources v1 List: %w", err)
}

func projectPodResourcesV1(wire *podresourcesv1.ListPodResourcesResponse) (*PodResourcesResponse, error) {
	invalid := func() (*PodResourcesResponse, error) {
		return nil, status.Error(codes.DataLoss, "malformed PodResources v1 List projection")
	}
	oversized := func() (*PodResourcesResponse, error) {
		return nil, status.Error(codes.ResourceExhausted, "PodResources v1 projection record limit exceeded")
	}
	if wire == nil {
		return invalid()
	}
	remaining := maxPodResourceRecords
	take := func(n int) bool {
		if n > remaining {
			return false
		}
		remaining -= n
		return true
	}
	if !take(len(wire.PodResources)) {
		return oversized()
	}
	out := &PodResourcesResponse{Pods: make([]PodResources, 0, len(wire.PodResources))}
	for _, p := range wire.PodResources {
		if p == nil {
			return invalid()
		}
		if !take(len(p.Containers)) {
			return oversized()
		}
		pod := PodResources{Namespace: p.Namespace, Name: p.Name, Containers: make([]ContainerResources, 0, len(p.Containers))}
		for _, c := range p.Containers {
			if c == nil {
				return invalid()
			}
			if !take(len(c.Devices)) || !take(len(c.DynamicResources)) {
				return oversized()
			}
			container := ContainerResources{Name: c.Name, Devices: make([]PluginDeviceGroup, 0, len(c.Devices)), Claims: make([]ClaimReference, 0, len(c.DynamicResources))}
			for _, d := range c.Devices {
				if d == nil {
					return invalid()
				}
				if !take(len(d.DeviceIds)) {
					return oversized()
				}
				container.Devices = append(container.Devices, PluginDeviceGroup{ResourceName: d.ResourceName, DeviceIDs: slices.Clone(d.DeviceIds)})
			}
			for _, claim := range c.DynamicResources {
				if claim == nil {
					return invalid()
				}
				// Retain the reference, never reinterpret a DRA/CDI ID as a
				// device-plugin ID or infer that the claim has no devices.
				container.Claims = append(container.Claims, ClaimReference{Namespace: claim.ClaimNamespace, Name: claim.ClaimName})
			}
			pod.Containers = append(pod.Containers, container)
		}
		out.Pods = append(out.Pods, pod)
	}
	return out, nil
}

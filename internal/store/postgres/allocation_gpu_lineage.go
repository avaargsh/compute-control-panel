package postgres

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

var ErrUnprovenAllocationGPU = errors.New("unproven current Allocation GPU lineage")

// AllocationGPUReadScope must be resolved by an authorized operator, including
// the Project grant and trusted provider/cluster/namespace binding. It is not
// a browser input contract or an authorization decision.
type AllocationGPUReadScope struct {
	TenantID, ProjectID, WorkloadID, AllocationID, ProviderID, PoolID, Namespace string
}

// AllocationGPUCreateLineage is a read-only identity fence, not an allocation
// or reservation authority. It supports the current, unchanged CREATE only.
type AllocationGPUCreateLineage struct {
	Scope                              AllocationGPUReadScope
	WorkloadVersion, AllocationVersion int64
	CreateVersion                      uint64
	Request                            provider.Request
	JobName, JobUID                    string
}

// AllocationGPUCreatePinReader is the read-only portion of the existing
// durable Kueue binding store. Production requires its restricted SQL role.
type AllocationGPUCreatePinReader interface {
	GetCreatePin(string, provider.Request) (provider.KueueCreatePin, bool, error)
}

func resolveAllocationGPUCreate(s AllocationGPUReadScope, d WorkloadDetails) (AllocationGPUCreateLineage, error) {
	fail := func() (AllocationGPUCreateLineage, error) {
		return AllocationGPUCreateLineage{}, ErrUnprovenAllocationGPU
	}
	for _, id := range []string{s.TenantID, s.ProjectID, s.WorkloadID, s.AllocationID, s.ProviderID, s.PoolID, s.Namespace} {
		if id == "" || len(id) > 253 || strings.IndexFunc(id, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
			return fail()
		}
	}
	w := d.Workload
	if d.HistoryTruncated || w.TenantID != s.TenantID || w.ProjectID != s.ProjectID || w.WorkloadID != s.WorkloadID || w.DesiredState != "ACTIVE" || w.DesiredGeneration <= 0 || w.Version <= 0 || !w.LatestAllocationID.Valid || w.LatestAllocationID.String != s.AllocationID {
		return fail()
	}
	var a Allocation
	found := false
	for _, v := range d.Allocations {
		if v.AllocationID != s.AllocationID {
			continue
		}
		if found {
			return fail()
		}
		a = v
		found = true
	}
	if !found || a.TenantID != s.TenantID || a.WorkloadID != s.WorkloadID || a.ProviderID != s.ProviderID || a.PoolID != s.PoolID || a.DesiredGeneration != w.DesiredGeneration || a.Version <= 0 || a.Phase != "BOUND" {
		return fail()
	}
	var c operation.Operation
	found = false
	for _, v := range d.Operations {
		if v.Generation != uint64(w.DesiredGeneration) {
			continue
		}
		// Do not select one convenient CREATE from competing current operations.
		if found {
			return fail()
		}
		c = v
		found = true
	}
	if !found || c.Validate() != nil || c.Kind != operation.Create || c.Status != operation.Succeeded || c.TenantID != s.TenantID || c.WorkloadID != s.WorkloadID || c.ProviderID != s.ProviderID || c.AllocationID != s.AllocationID || c.ProviderResourceUID == "" {
		return fail()
	}
	namespace, name, ok := strings.Cut(c.ProviderResourceID, "/")
	if !ok || namespace != s.Namespace || name == "" || strings.Contains(name, "/") {
		return fail()
	}
	req := provider.Request{OperationID: c.ID, TenantID: c.TenantID, WorkloadID: c.WorkloadID, ProviderID: c.ProviderID, IdempotencyKey: c.IdempotencyKey, RequestDigest: c.RequestDigest, DesiredGeneration: c.Generation, Kind: c.Kind, TargetResourceID: c.TargetResourceID, TargetResourceUID: c.TargetResourceUID}
	return AllocationGPUCreateLineage{Scope: s, WorkloadVersion: w.Version, AllocationVersion: a.Version, CreateVersion: c.Version, Request: req, JobName: name, JobUID: c.ProviderResourceUID}, nil
}

func validateAllocationGPUCreatePin(s AllocationGPUReadScope, l AllocationGPUCreateLineage, p provider.KueueCreatePin) error {
	if p.Namespace != s.Namespace || p.Name != l.JobName || p.UID != l.JobUID || p.Request != l.Request {
		return ErrUnprovenAllocationGPU
	}
	return nil
}

// ReadAllocationGPUCreateLineage reads the existing repeatable-read Workload
// history and immutable Job pin. The caller supplies trusted, scoped SQL
// connections (including search_path) and independently enforces Project grants.
// The two stores are not read in a single transaction.
func (r *Repository) ReadAllocationGPUCreateLineage(ctx context.Context, s AllocationGPUReadScope, pins AllocationGPUCreatePinReader) (AllocationGPUCreateLineage, error) {
	if r == nil || pins == nil || ctx.Err() != nil {
		return AllocationGPUCreateLineage{}, ErrUnprovenAllocationGPU
	}
	d, err := r.GetWorkloadDetails(ctx, s.TenantID, s.WorkloadID)
	if err != nil {
		return AllocationGPUCreateLineage{}, ErrUnprovenAllocationGPU
	}
	l, err := resolveAllocationGPUCreate(s, d)
	if err != nil {
		return AllocationGPUCreateLineage{}, err
	}
	p, ok, err := pins.GetCreatePin(s.Namespace, l.Request)
	if err != nil || !ok || ctx.Err() != nil || validateAllocationGPUCreatePin(s, l, p) != nil {
		return AllocationGPUCreateLineage{}, ErrUnprovenAllocationGPU
	}
	return l, nil
}

// AllocationScheduledPluginInputs carries only a current CREATE candidate and
// scoped observations. No readiness, release, admission or billing authority.
type AllocationScheduledPluginInputs struct {
	Lineage AllocationGPUCreateLineage
	Inputs  provider.ScheduledPluginInputs
}

// CollectAllocationScheduledPluginInputs reuses the durable lineage and the
// existing DRA/kubelet collector. The independently authorized query and Node
// remain operator inputs. No database transaction spans the external reads.
// The legacy pin reader has its own timeout, so a pin read may outlive ctx;
// cancellation is checked before returning any result.
func (r *Repository) CollectAllocationScheduledPluginInputs(ctx context.Context, s AllocationGPUReadScope, pins AllocationGPUCreatePinReader, reader *provider.KubernetesObservationReader, q provider.DRAMultiSliceQuery, kubelet gpuobservation.PodResourcesReader, maxWindow time.Duration) (AllocationScheduledPluginInputs, error) {
	if r == nil || pins == nil || reader == nil || kubelet == nil {
		return AllocationScheduledPluginInputs{}, ErrUnprovenAllocationGPU
	}
	return collectAllocationScheduledPluginInputs(ctx, s, q, maxWindow, func(ctx context.Context) (AllocationGPUCreateLineage, error) {
		return r.ReadAllocationGPUCreateLineage(ctx, s, pins)
	}, func(ctx context.Context) (provider.ScheduledPluginInputs, error) {
		return reader.CollectScheduledPluginInputs(ctx, q, kubelet, maxWindow)
	})
}

func collectAllocationScheduledPluginInputs(ctx context.Context, s AllocationGPUReadScope, q provider.DRAMultiSliceQuery, maxWindow time.Duration, lineage func(context.Context) (AllocationGPUCreateLineage, error), collect func(context.Context) (provider.ScheduledPluginInputs, error)) (AllocationScheduledPluginInputs, error) {
	fail := func() (AllocationScheduledPluginInputs, error) {
		return AllocationScheduledPluginInputs{}, ErrUnprovenAllocationGPU
	}
	if maxWindow <= 0 || maxWindow > 30*time.Second || ctx.Err() != nil {
		return fail()
	}
	ctx, cancel := context.WithTimeout(ctx, maxWindow)
	defer cancel()
	before, err := lineage(ctx)
	if err != nil || ctx.Err() != nil || before.Scope != s || q.Devices.Pod.Claim.Namespace != s.Namespace || q.Devices.Pod.ExpectedJobUID != before.JobUID {
		return fail()
	}
	inputs, err := collect(ctx)
	if err != nil || ctx.Err() != nil {
		return fail()
	}
	after, err := lineage(ctx)
	if err != nil || ctx.Err() != nil || after != before {
		return fail()
	}
	return AllocationScheduledPluginInputs{Lineage: before, Inputs: inputs}, nil
}

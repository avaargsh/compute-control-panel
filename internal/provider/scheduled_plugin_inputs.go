package provider

import (
	"context"
	"reflect"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

// ScheduledPluginInputs carries bounded, read-only inputs for the existing
// pd.CompareScheduledPluginOccupancy. It is not an authenticated receipt or
// proof of physical preparation, capacity, release or billing finality.
type ScheduledPluginInputs struct {
	Scheduled           []pd.ScheduledDevice
	Observed            gpuobservation.CorrelatedObservation
	ScheduledObservedAt time.Time
}

// CollectScheduledPluginInputs brackets scoped PodResources with two complete
// scheduler-side DRA readbacks. The operator must establish the authorized
// query, namespace, cluster, local kubelet/Node binding and clock integrity.
// Sequential reads are not an atomic snapshot or a historical Claim UID proof.
func (r *KubernetesObservationReader) CollectScheduledPluginInputs(ctx context.Context, q DRAMultiSliceQuery, reader gpuobservation.PodResourcesReader, maxWindow time.Duration) (ScheduledPluginInputs, error) {
	if r == nil || reader == nil {
		return ScheduledPluginInputs{}, ErrInvalidDRAObservation
	}
	if _, ok := q.validate(); !ok {
		return ScheduledPluginInputs{}, ErrInvalidDRAObservation
	}
	return collectScheduledPluginInputs(ctx, q, maxWindow, func(ctx context.Context) (DRAMultiSliceObservation, error) {
		return r.ObserveDRAMultiSlice(ctx, q)
	}, func(ctx context.Context) (gpuobservation.CorrelatedObservation, error) {
		return r.CollectScopedPodResources(ctx, reader, q.Devices.Pod.ExpectedNodeName, q.ExpectedNodeUID, q.Devices.Pod.Claim.Namespace, maxWindow)
	})
}

func collectScheduledPluginInputs(ctx context.Context, q DRAMultiSliceQuery, maxWindow time.Duration, dra func(context.Context) (DRAMultiSliceObservation, error), scoped func(context.Context) (gpuobservation.CorrelatedObservation, error)) (ScheduledPluginInputs, error) {
	fail := func() (ScheduledPluginInputs, error) { return ScheduledPluginInputs{}, ErrInvalidDRAObservation }
	if maxWindow <= 0 || maxWindow > 30*time.Second || ctx.Err() != nil {
		return fail()
	}
	ctx, cancel := context.WithTimeout(ctx, maxWindow)
	defer cancel()
	started := time.Now().UTC()
	before, err := dra(ctx)
	if err != nil || ctx.Err() != nil {
		return fail()
	}
	qPod := q.Devices.Pod
	pod, claim := before.PodClaim.Pod, before.PodClaim.Claim
	if before.PhysicalPrepared || before.NodeUID != q.ExpectedNodeUID || before.PodClaim.NodeName != qPod.ExpectedNodeName || pod.Namespace != qPod.Claim.Namespace || claim.Namespace != pod.Namespace || pod.Name != qPod.Claim.PodName || pod.UID != qPod.Claim.ExpectedPodUID || claim.Name != qPod.Claim.ClaimName || claim.UID != qPod.Claim.ExpectedClaimUID || len(before.Devices) == 0 || len(before.Devices) > 128 || pod.ResourceVersion == "" || claim.ResourceVersion == "" {
		return fail()
	}
	firstFinished := time.Now().UTC()
	obs, err := scoped(ctx)
	secondStarted := time.Now().UTC()
	if err != nil || ctx.Err() != nil || firstFinished.Before(started) || obs.Namespace != pod.Namespace || obs.NodeUID != before.NodeUID || obs.Snapshot.StartedAt.Before(firstFinished) || obs.Snapshot.FinishedAt.Before(obs.Snapshot.StartedAt) || obs.Snapshot.FinishedAt.After(secondStarted) {
		return fail()
	}
	for _, p := range obs.Pods {
		if p.Namespace != pod.Namespace || p.NodeName != before.PodClaim.NodeName || p.Deleting || ((p.Name == pod.Name || p.UID == pod.UID) && (p.Name != pod.Name || p.UID != pod.UID || p.ResourceVersion != pod.ResourceVersion)) {
			return fail()
		}
	}
	after, err := dra(ctx)
	finished := time.Now().UTC()
	if err != nil || ctx.Err() != nil || !reflect.DeepEqual(before, after) || finished.Before(secondStarted) || !finished.Before(started.Add(maxWindow)) {
		return fail()
	}
	out := ScheduledPluginInputs{Observed: obs, ScheduledObservedAt: started}
	for _, d := range before.Devices {
		if d.NodeUID != before.NodeUID || d.ShareID != "" || d.SliceUID == "" || d.SliceResourceVersion == "" {
			return fail()
		}
		out.Scheduled = append(out.Scheduled, pd.ScheduledDevice{Driver: d.Driver, Pool: d.Pool, Device: d.Device, ClaimUID: claim.UID, ClaimResourceVersion: claim.ResourceVersion, PodUID: pod.UID, PodResourceVersion: pod.ResourceVersion, NodeUID: d.NodeUID, SliceUID: d.SliceUID, SliceResourceVersion: d.SliceResourceVersion})
	}
	return out, nil
}

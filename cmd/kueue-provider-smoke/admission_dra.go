package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// singleWorkloadDRAEvidence joins already validated reader observations. The
// surrounding collection rechecks the durable Job identity after DRA reads.
// Simulated inventory never promotes the CCP allocation lifecycle.
func singleWorkloadDRAEvidence(pin provider.KueueCreatePin, first, second provider.KueueJobCollection, inv provider.DRAPoolInventoryObservation) (map[string]any, error) {
	placed, err := projectStablePinnedPlacement(pin, first, second)
	p := inv.PodClaim
	if err != nil || p.Pod != first.Evidence.Pod || p.NodeName != placed.NodeName ||
		p.Claim.PodUID != p.Pod.UID || p.Claim.Claim.Namespace != p.Pod.Namespace ||
		p.Claim.Claim.UID == "" || p.Claim.Claim.ResourceVersion == "" ||
		p.Claim.Device.Driver == "" || p.Claim.Device.Pool == "" || p.Claim.Device.Device == "" ||
		inv.Slice.UID == "" || inv.Slice.ResourceVersion == "" {
		return nil, provider.ErrInvalidDRAObservation
	}
	req := pin.Request
	return map[string]any{
		"case_id": "M1-SINGLE-WORKLOAD-DRA", "environment": "DISPOSABLE_KIND", "device_authority": "SIMULATED_DEVICE_ONLY",
		"ccp_commit": nil, "tenant_id": req.TenantID, "workload_id": req.WorkloadID, "allocation_id": nil,
		"operation_id": req.OperationID, "operation_generation": req.DesiredGeneration,
		"job_uid": placed.JobUID, "kueue_workload_uid": placed.WorkloadUID,
		"pod_uid": p.Pod.UID, "pod_owner_job_uid": first.Evidence.PodOwnerJobUID, "pod_node": p.NodeName,
		"resourceclaim_uid": p.Claim.Claim.UID,
		"kueue_admitted":    placed.Admitted, "quota_reserved": placed.QuotaReserved,
		"pod_scheduled": placed.PodScheduled, "claim_allocated": true,
		"device":                map[string]any{"driver": p.Claim.Device.Driver, "pool": p.Claim.Device.Pool, "device": p.Claim.Device.Device, "resourceslice_uid": inv.Slice.UID},
		"resource_versions":     map[string]string{"job": placed.JobResourceVersion, "kueue_workload": placed.WorkloadResourceVersion, "pod": p.Pod.ResourceVersion, "resourceclaim": p.Claim.Claim.ResourceVersion, "resourceslice": inv.Slice.ResourceVersion},
		"physical_gpu_verified": false, "allocation_ready": false, "allocation_released": false, "cost_final": false,
		"quota_device_causality": "UNKNOWN",
	}, nil
}

func admissionInspectDRA(getenv func(string) string, out io.Writer) error {
	adapter, err := openAdmissionAdapter(getenv)
	if err != nil {
		return err
	}
	db, store, err := openAdmissionPinStore(getenv)
	if err != nil {
		return err
	}
	defer db.Close()
	pin, err := loadAdmissionPin(store)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	first, err := adapter.CollectCreate(ctx, pin.Request)
	if err != nil {
		return err
	}
	endpoint, err := apiEndpoint(getenv)
	if err != nil {
		return err
	}
	ca, token := durableCredentialPaths(getenv)
	reader, err := provider.NewServiceAccountKubernetesObservationReader(endpoint, ca, token)
	if err != nil {
		return err
	}
	queue, err := reader.ObserveQueueBinding(ctx, provider.KueueQueueBindingQuery{
		Job:            provider.KubernetesJobQuery{Namespace: pin.Namespace, JobName: pin.Name, ExpectedJobUID: pin.UID, TenantID: pin.Request.TenantID, WorkloadID: pin.Request.WorkloadID, DesiredGeneration: pin.Request.DesiredGeneration},
		LocalQueueName: admissionLocalQueue, LocalQueueUID: getenv("CCP_KUEUE_LOCAL_QUEUE_UID"),
		ClusterQueueName: admissionLocalQueue, ClusterQueueUID: getenv("CCP_KUEUE_CLUSTER_QUEUE_UID"),
	})
	if err != nil {
		return err
	}
	if queue.Job != first.Evidence || queue.Stage != first.Stage {
		return provider.ErrUncorrelatedReleaseEvidence
	}
	draQuery := provider.DRAPodClaimQuery{
		Claim: provider.DRAClaimQuery{Namespace: pin.Namespace, ClaimName: getenv("CCP_KUEUE_DRA_CLAIM"), ExpectedClaimUID: getenv("CCP_KUEUE_DRA_CLAIM_UID"),
			PodName: first.Evidence.Pod.Name, ExpectedPodUID: first.Evidence.Pod.UID, Request: "gpu", Driver: getenv("CCP_KUEUE_DRA_DRIVER"), Pool: getenv("CCP_KUEUE_DRA_POOL"), Device: getenv("CCP_KUEUE_DRA_DEVICE")},
		ExpectedJobUID: pin.UID, ExpectedNodeName: first.Evidence.PodNodeName, PodClaimAlias: "gpu",
		ClaimTemplateName: getenv("CCP_KUEUE_DRA_TEMPLATE"),
	}
	inv, err := reader.ObserveDRAPoolInventory(ctx, provider.DRAPoolInventoryQuery{Pod: draQuery})
	if err != nil {
		// Disposable smoke diagnostics only: separate the exact Claim,
		// Pod->Claim and ResourceSlice inventory stages. All probes retain
		// the same authenticated read-only Kubernetes reader and UID pins.
		_, claimErr := reader.ObserveDRAClaim(ctx, draQuery.Claim)
		_, podErr := reader.ObserveDRAPodClaim(ctx, draQuery)
		return fmt.Errorf("same-workload DRA observation: %w (claim=%v, pod=%v)", err, claimErr, podErr)
	}
	second, err := adapter.CollectCreate(ctx, pin.Request)
	if err != nil {
		return err
	}
	evidence, err := singleWorkloadDRAEvidence(pin, first, second, inv)
	if err != nil {
		return err
	}
	obs, err := stableJobObservation(ctx, func(ctx context.Context) (operation.Observation, error) {
		return adapter.Inspect(ctx, pin.Request)
	})
	if err != nil {
		return err
	}
	if obs.Result != operation.ResourcePresent || obs.ResourceUID != pin.UID || obs.ResourceID != pin.Namespace+"/"+pin.Name {
		return provider.ErrInvalidDRAObservation
	}
	// Persist the exact observed allocation before the later DELETE process.
	// The snapshot is API history, not device-release authority.
	remove := admissionDeleteRequest(pin.Namespace+"/"+pin.Name, pin.UID)
	podClaim := inv.PodClaim
	deviceSet := provider.DRADeviceSetObservation{
		Pod: podClaim.Pod, Claim: podClaim.Claim.Claim, NodeName: podClaim.NodeName,
		ClaimTemplateName: draQuery.ClaimTemplateName, PodClaimAlias: podClaim.PodClaimAlias,
		ConsumerContainer: podClaim.ConsumerContainer, Devices: []provider.DRAAllocatedDevice{podClaim.Claim.Device},
	}
	snapshot, err := adapter.RecordPreDeleteDRASnapshot(ctx, remove, first, deviceSet)
	if err != nil {
		return fmt.Errorf("persist pre-delete DRA snapshot: %w", err)
	}
	// Persist the already UID-pinned queue observation before emitting the
	// smoke seed. A partial capture is not sufficient for release inspection.
	if err := store.PutPreDeleteQueueHistory(ctx, snapshot, queue); err != nil {
		return fmt.Errorf("persist pre-delete queue history: %w", err)
	}
	evidence["pre_delete_queue_history_persisted"] = true
	evidence["pre_delete_snapshot_digest"] = snapshot.Digest
	evidence["create_generation"] = snapshot.CreateGeneration
	evidence["delete_generation"] = snapshot.DeleteGeneration
	evidence["release_seed"] = admissionReleaseSeed{Pin: pin, Queue: queue, PodClaim: inv.PodClaim}
	commit, err := checkedSmokeSourceCommit(getenv)
	if err != nil {
		return err
	}
	evidence["ccp_commit"] = commit
	evidence["ccp_commit_source"] = "CI_CHECKOUT_UNATTESTED"
	return writeDurable(out, evidence)
}

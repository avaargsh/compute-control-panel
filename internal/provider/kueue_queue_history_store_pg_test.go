package provider

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestPostgresPreDeleteQueueHistoryStore(t *testing.T) {
	db := openProviderPostgresDB(t)
	store, err := NewPostgresKueueJobBindingStore(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	create := uniqueKueueRequest(t)
	const namespace = "tenant-a"
	suffix := strings.TrimPrefix(create.OperationID, "op-")
	jobName, jobUID := "job-"+suffix, "uid-"+suffix
	remove := preDeleteDeleteRequest(create, namespace, jobName, jobUID)
	if err := store.PutCreatePin(namespace, create, jobName, jobUID); err != nil {
		t.Fatal(err)
	}
	pin, err := store.PutPreDeleteDRASnapshot(namespace, remove,
		preDeleteSnapshotFixture(create, remove, namespace, jobName, jobUID))
	if err != nil {
		t.Fatal(err)
	}
	q := previousReservedQueue()
	q.Stage = KueuePodPlaced
	q.Job.TenantID, q.Job.JobTenantID = create.TenantID, create.TenantID
	q.Job.WorkloadID, q.Job.JobWorkloadID = create.WorkloadID, create.WorkloadID
	q.Job.DesiredGeneration, q.Job.JobDesiredGeneration = create.DesiredGeneration, create.DesiredGeneration
	q.Job.Job, q.Job.KueueWorkload, q.Job.Pod = pin.Job, pin.KueueWorkload, pin.Pod
	q.Job.KueueOwnerJobUID, q.Job.PodOwnerJobUID = jobUID, jobUID
	q.Job.PodNodeName, q.Job.PodScheduled = pin.NodeName, true
	q.Job.KueueAdmitted = true
	q.Job.KueueAdmissionCondition = KueueConditionEvidence{Status: "True"}
	q.Job.KueuePodSetAssignmentsJSON = "[]"
	if _, ok, err := store.GetPreDeleteQueueHistory(ctx, pin); err != nil || ok {
		t.Fatalf("legacy snapshot unexpectedly has queue history: ok=%t err=%v", ok, err)
	}
	if err := store.RequirePreDeleteQueueHistory(ctx, namespace, remove, pin.ClaimTemplateName); !errors.Is(err, ErrPreDeleteDRASnapshotRequired) {
		t.Fatalf("missing queue history did not block DELETE: %v", err)
	}
	if err := store.PutPreDeleteQueueHistory(ctx, pin, q); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewPostgresKueueJobBindingStore(db)
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err := restarted.GetPreDeleteQueueHistory(ctx, pin)
	if err != nil || !ok || got != q {
		t.Fatalf("queue history readback: %+v ok=%t err=%v", got, ok, err)
	}
	if err := restarted.RequirePreDeleteQueueHistory(ctx, namespace, remove, pin.ClaimTemplateName); err != nil {
		t.Fatalf("valid history did not permit smoke DELETE preflight: %v", err)
	}
	for _, tc := range []struct {
		name string
		edit func(*Request)
	}{
		{"foreign tenant", func(r *Request) { r.TenantID = "other" }},
		{"foreign provider", func(r *Request) { r.ProviderID = "other" }},
		{"successor UID", func(r *Request) { r.TargetResourceUID = "successor" }},
		{"generation", func(r *Request) { r.DesiredGeneration++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := remove
			tc.edit(&changed)
			if err := restarted.RequirePreDeleteQueueHistory(ctx, namespace, changed, pin.ClaimTemplateName); err == nil {
				t.Fatal("mismatched DELETE preflight passed")
			}
		})
	}
	if err := restarted.RequirePreDeleteQueueHistory(ctx, namespace, remove, "other-template"); err == nil {
		t.Fatal("different ClaimTemplate passed preflight")
	}
	changed := q
	changed.LocalQueue.UID = "successor"
	if err := restarted.PutPreDeleteQueueHistory(ctx, pin, changed); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("changed queue history accepted: %v", err)
	}
	foreign := pin
	foreign.TenantID = "other"
	if _, ok, err := restarted.GetPreDeleteQueueHistory(ctx, foreign); err == nil || ok {
		t.Fatalf("foreign snapshot accepted: ok=%t err=%v", ok, err)
	}
	if err := store.PutDeleteTombstone(namespace, remove, jobName, jobUID, false); err != nil {
		t.Fatal(err)
	}
	if err := restarted.PutPreDeleteQueueHistory(ctx, pin, q); err != nil {
		t.Fatalf("identical replay after DELETE rejected: %v", err)
	}
}

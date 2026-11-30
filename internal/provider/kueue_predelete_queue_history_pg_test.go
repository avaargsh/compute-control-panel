package provider

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestPostgresPreDeleteQueueHistory(t *testing.T) {
	db := openProviderPostgresDB(t)
	store, err := NewPostgresKueueJobBindingStore(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, late := range []bool{false, true} {
		create := uniqueKueueRequest(t)
		const namespace = "tenant-a"
		suffix := strings.TrimPrefix(create.OperationID, "op-")
		jobName, jobUID := "job-"+suffix, "uid-"+suffix
		remove := preDeleteDeleteRequest(create, namespace, jobName, jobUID)
		if err := store.PutCreatePin(namespace, create, jobName, jobUID); err != nil {
			t.Fatal(err)
		}
		snapshot, err := store.PutPreDeleteDRASnapshot(namespace, remove,
			preDeleteSnapshotFixture(create, remove, namespace, jobName, jobUID))
		if err != nil {
			t.Fatal(err)
		}
		q := previousReservedQueue()
		q.Stage = KueuePodPlaced
		q.Job.TenantID, q.Job.JobTenantID = create.TenantID, create.TenantID
		q.Job.WorkloadID, q.Job.JobWorkloadID = create.WorkloadID, create.WorkloadID
		q.Job.DesiredGeneration, q.Job.JobDesiredGeneration = create.DesiredGeneration, create.DesiredGeneration
		q.Job.Job, q.Job.KueueWorkload, q.Job.Pod = snapshot.Job, snapshot.KueueWorkload, snapshot.Pod
		q.Job.KueueOwnerJobUID, q.Job.PodOwnerJobUID = jobUID, jobUID
		q.Job.PodNodeName, q.Job.PodScheduled = snapshot.NodeName, true
		q.Job.KueueAdmitted = true
		q.Job.KueueAdmissionCondition = KueueConditionEvidence{Status: "True"}
		raw, err := json.Marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		const insert = `INSERT INTO public.kueue_pre_delete_queue_history
			(namespace,tenant_id,delete_operation_id,snapshot_digest,queue_evidence,evidence_digest)
			VALUES($1,$2,$3,$4,$5::jsonb,$6)`
		digest := "sha256:" + strings.Repeat("a", 64)
		if late {
			if err := store.PutDeleteTombstone(namespace, remove, jobName, jobUID, false); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.ExecContext(ctx, insert, namespace, create.TenantID, remove.OperationID,
			"sha256:"+strings.Repeat("b", 64), raw, digest); postgresSQLState(err) != "23514" {
			t.Fatalf("wrong snapshot digest accepted: %v", err)
		}
		_, err = db.ExecContext(ctx, insert, namespace, create.TenantID, remove.OperationID,
			snapshot.Digest, raw, digest)
		if late {
			if postgresSQLState(err) != "55000" {
				t.Fatalf("late history accepted: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `UPDATE public.kueue_pre_delete_queue_history
			SET evidence_digest=$4 WHERE namespace=$1 AND tenant_id=$2 AND delete_operation_id=$3`,
			namespace, create.TenantID, remove.OperationID, digest); postgresSQLState(err) != "55000" {
			t.Fatalf("history rewrite accepted: %v", err)
		}
		if _, err := db.ExecContext(ctx, `DELETE FROM public.kueue_pre_delete_queue_history
			WHERE namespace=$1 AND tenant_id=$2 AND delete_operation_id=$3`,
			namespace, create.TenantID, remove.OperationID); postgresSQLState(err) != "55000" {
			t.Fatalf("history deletion accepted: %v", err)
		}
	}
}

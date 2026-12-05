package httpapi

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

func TestDRAReleaseEvidenceSameTxPostgres(t *testing.T) {
	t.Run("independent_signers", func(t *testing.T) { testDRAReleaseEvidenceSameTxPostgres(t, false, false, false) })
	t.Run("reused_driver_key", func(t *testing.T) { testDRAReleaseEvidenceSameTxPostgres(t, true, false, false) })
	t.Run("history_expires_while_driver_locked", func(t *testing.T) { testDRAReleaseEvidenceSameTxPostgres(t, false, true, false) })
}

func TestDRAReleaseCommitPostgres(t *testing.T) {
	testDRAReleaseEvidenceSameTxPostgres(t, false, false, true)
}

func testDRAReleaseEvidenceSameTxPostgres(t *testing.T, reuseDriver, expireHistory, commitRelease bool) {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not configured")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	repo, err := postgres.NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	suffix := providerManagementTestSuffix(t)
	scope := DRAHistoryScope{"tenant-" + suffix, "provider-" + suffix, "cluster-" + suffix, "tenant-" + suffix}
	workload, allocation := "workload-"+suffix, "allocation-"+suffix
	digest := "sha256:" + strings.Repeat("a", 64)
	if _, _, err = repo.RegisterProvider(ctx, postgres.ProviderRegistration{ProviderID: scope.ProviderID, ClusterScope: scope.ClusterID, AdapterSource: "fixture", AdapterVersion: "v1", CapabilityDigest: digest}); err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"project_id":"release-test"}`)
	requestDigest, err := postgres.DigestRequest(raw)
	if err != nil {
		t.Fatal(err)
	}
	create := operation.Operation{ID: "create-" + suffix, TenantID: scope.TenantID, WorkloadID: workload, AllocationID: allocation, ProviderID: scope.ProviderID, IdempotencyKey: "create-" + suffix, RequestDigest: digest, Generation: 1, Version: 1, Kind: operation.Create, Status: operation.Pending}
	accepted, fresh, err := repo.AcceptWorkload(ctx, postgres.AcceptWorkloadParams{Workload: postgres.CreateWorkloadParams{WorkloadID: workload, TenantID: scope.TenantID, ProjectID: "release-test", OwnerService: "agent-runtime", OwnerResourceType: "run", OwnerResourceID: "fixture", NormalizedRequest: raw, RequestDigest: requestDigest, IdempotencyKey: "request-" + suffix, EventID: "accepted-" + suffix, CorrelationID: "corr-" + suffix}, AllocationID: allocation, ProviderID: scope.ProviderID, PoolID: "pool-a", Operation: create, OperationEventID: "pending-" + suffix})
	if err != nil || !fresh {
		t.Fatalf("accept: %v %v", fresh, err)
	}
	create = accepted.Operation
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	job := provider.KubernetesResourceRef{Namespace: scope.Namespace, Name: "job-a", UID: "job-" + suffix, ResourceVersion: "11"}
	pod := provider.KubernetesResourceRef{Namespace: scope.Namespace, Name: "pod-a", UID: "pod-" + suffix, ResourceVersion: "21"}
	claim := provider.KubernetesResourceRef{Namespace: scope.Namespace, Name: "claim-a", UID: "claim-" + suffix, ResourceVersion: "31"}
	resourceID := job.Namespace + "/" + job.Name
	exec("UPDATE public.compute_operations SET status='SUCCEEDED', provider_resource_id=$3, provider_resource_uid=$4, version=version+1 WHERE tenant_id=$1 AND compute_operation_id=$2", scope.TenantID, create.ID, resourceID, job.UID)
	exec("UPDATE public.compute_workloads SET desired_generation=2, desired_state='DELETE_REQUESTED', observed_phase='RELEASING', version=version+1 WHERE tenant_id=$1 AND workload_id=$2", scope.TenantID, workload)
	exec("UPDATE public.compute_allocations SET phase='RELEASING',version=version+1 WHERE tenant_id=$1 AND allocation_id=$2", scope.TenantID, allocation)
	remove := operation.Operation{ID: "delete-" + suffix, TenantID: scope.TenantID, WorkloadID: workload, ProviderID: scope.ProviderID, IdempotencyKey: "delete-" + suffix, RequestDigest: digest, Generation: 2, Version: 1, Kind: operation.Delete, Status: operation.Pending, TargetResourceID: resourceID, TargetResourceUID: job.UID}
	remove, _, err = repo.CreateOperation(ctx, remove, "delete-pending-"+suffix, "corr-"+suffix)
	if err != nil {
		t.Fatal(err)
	}
	remove, err = repo.ClaimOperation(ctx, scope.TenantID, remove.ID, remove.Version, "fixture", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	remove, err = repo.StartOperation(ctx, scope.TenantID, remove.ID, remove.Version, "fixture", remove.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	remove, err = repo.MarkOperationUnknown(ctx, scope.TenantID, remove.ID, remove.Version, "fixture", remove.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	remove, err = repo.BeginOperationReconciliation(ctx, scope.TenantID, remove.ID, remove.Version, "", 0, "fixture", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var now time.Time
	if err = db.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	now = now.UTC()
	obs := operation.Observation{OperationID: remove.ID, TenantID: scope.TenantID, WorkloadID: workload, ProviderID: scope.ProviderID, DesiredGeneration: 2, Result: operation.TargetAbsent, TargetResourceID: resourceID, TargetResourceUID: job.UID, ResourceVersion: "delete-rv", ObservedAt: now}
	remove, err = repo.ReconcileOperation(ctx, scope.TenantID, remove.ID, remove.Version, "fixture", remove.FenceToken, postgres.InspectionEvidence{ObservationID: "obs-" + suffix, EventID: "reconciled-" + suffix, CorrelationID: "corr-" + suffix, Source: "fixture", AdapterVersion: "v1", Observation: obs})
	if err != nil || remove.Status != operation.Succeeded {
		t.Fatalf("reconcile: %v %v", remove.Status, err)
	}
	device := provider.DRAAllocatedDevice{Request: "gpu", Driver: "gpu.example.com", Pool: "pool-a", Device: "device-a"}
	q := provider.KueueQueueBindingEvidence{Job: provider.KueueJobEvidence{TenantID: scope.TenantID, WorkloadID: workload, DesiredGeneration: 1, JobTenantID: scope.TenantID, JobWorkloadID: workload, JobDesiredGeneration: 1, Job: job, Pod: pod, PodOwnerJobUID: job.UID, PodScheduled: true, PodNodeName: "node-a", KueueWorkload: provider.KubernetesResourceRef{Namespace: scope.Namespace, Name: "kueue-a", UID: "queue-" + suffix, ResourceVersion: "22"}, KueueOwnerJobUID: job.UID, KueueClusterQueue: "cq-a", KueueQuotaReserved: true, KueueQuotaCondition: provider.KueueConditionEvidence{Status: "True"}, KueueAdmitted: true, KueueAdmissionCondition: provider.KueueConditionEvidence{Status: "True"}, KueuePodSetAssignmentsJSON: "[]"}, Stage: provider.KueuePodPlaced, LocalQueue: provider.KubernetesResourceRef{Namespace: scope.Namespace, Name: "lq-a", UID: "local-" + suffix, ResourceVersion: "51"}, ClusterQueue: provider.KubernetesResourceRef{Name: "cq-a", UID: "cq-" + suffix, ResourceVersion: "61"}}
	pin := provider.KueuePreDeleteDRASnapshot{Namespace: scope.Namespace, TenantID: scope.TenantID, WorkloadID: workload, ProviderID: scope.ProviderID, CreateOperationID: create.ID, DeleteOperationID: remove.ID, CreateGeneration: 1, DeleteGeneration: 2, Job: job, KueueWorkload: q.Job.KueueWorkload, Pod: pod, NodeName: "node-a", Claim: claim, ClaimTemplateName: "gpu-template", PodClaimAlias: "gpu", ConsumerContainer: "worker", Devices: []provider.DRAAllocatedDevice{device}, Source: "fixture", AdapterVersion: "v1", ObservedAt: now.Add(-time.Minute)}
	pinRaw, err := json.Marshal(pin)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(pinRaw)
	pin.Digest = "sha256:" + hex.EncodeToString(hash[:])
	ops, err := repo.ReadHistoricalReleaseOperations(ctx, pin)
	if err != nil {
		t.Fatal(err)
	}
	candidate, err := provider.AssembleDRAHistoricalCandidate(pin, q, ops.Create, ops.Delete, ops.Absence.Observation)
	if err != nil {
		t.Fatal(err)
	}
	// Synthetic current Kubernetes observations: these test correlation, not real hardware.
	candidate.PodAbsent = provider.KubernetesPodAbsentObservation{PreviousPod: pod, PodListResourceVersion: "100"}
	candidate.QuotaCleared = provider.KueueQuotaClearedObservation{PreviousWorkload: q.Job.KueueWorkload, WorkloadListResourceVersion: "101", LocalQueue: q.LocalQueue, ClusterQueue: q.ClusterQueue}
	currentClaim := claim
	currentClaim.ResourceVersion = "32"
	candidate.ClaimUnallocated = provider.DRAClaimUnallocatedObservation{PreviousClaim: claim, PreviousPodUID: pod.UID, PreviousDevice: device, CurrentClaim: currentClaim}
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	event := provider.DRAUnprepareEvent{Version: "ccp.dra.node-unprepare.v1", ClusterID: scope.ClusterID, SourceID: "driver-" + suffix, KeyID: "driver-key-" + suffix, EventID: "event-" + suffix, RPC: "NodeUnprepareResources", Result: "SUCCESS", Driver: device.Driver, NodeName: "node-a", ClaimNamespace: scope.Namespace, ClaimName: claim.Name, ClaimUID: claim.UID, PodUID: pod.UID, AllocatedClaimResourceVersion: claim.ResourceVersion, AllocatedDevice: device, CompletedAt: now.Add(-10 * time.Second)}
	eventRaw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	signed := provider.SignedDRAUnprepare{Event: event, Signature: ed25519.Sign(private, append([]byte("CCP:DRA:NodeUnprepareResources:v1\n"), eventRaw...))}
	verifier, err := provider.NewDRAUnprepareVerifier(provider.DRAUnprepareAuthority{ClusterID: scope.ClusterID, SourceID: event.SourceID, KeyID: event.KeyID, Driver: event.Driver, PublicKey: public}, 10*time.Minute, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO public.dra_unprepare_source_keys(cluster_id,source_id,key_id,tenant_id,provider_id,driver,public_key,valid_from,valid_until,maximum_age_seconds,future_skew_seconds) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,600,30)`, scope.ClusterID, event.SourceID, event.KeyID, scope.TenantID, scope.ProviderID, event.Driver, []byte(public), now.Add(-time.Hour), now.Add(time.Hour))
	digests, err := draHistoryContentDigests(scope, pin, q, ops)
	if err != nil {
		t.Fatal(err)
	}
	ids := [2]DRAHistorySourceIdentity{
		{SourceID: DRAHistoryCollector + "-" + suffix, KeyID: "history-key-" + suffix},
		{SourceID: DRAHistoryProvider + "-" + suffix, KeyID: "history-key-" + suffix},
	}
	probe := func(c provider.ReleaseEvidenceCandidate, s provider.SignedDRAUnprepare) error {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			return err
		}
		defer tx.Rollback()
		f, err := postgres.ResolveReleaseCommitFence(ctx, tx, scope.TenantID, workload, allocation, create.ID, remove.ID)
		if err != nil {
			return err
		}
		return validateDRAReleaseEvidenceSameTx(ctx, tx, scope, ids, f, verifier, c, s, now)
	}
	if err := probe(candidate, signed); !errors.Is(err, provider.ErrDRAReceiptSourceUntrusted) {
		t.Fatalf("missing history pair: %v", err)
	}
	for i, role := range []string{DRAHistoryCollector, DRAHistoryProvider} {
		pub, priv, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		if reuseDriver && i == 0 {
			pub, priv = public, private
		}
		observed := pin.ObservedAt
		if i == 1 {
			observed = ops.Absence.Observation.ObservedAt
		}
		st := DRAHistoryStatement{Scope: scope, Role: role, SourceID: ids[i].SourceID, KeyID: ids[i].KeyID, ContentDigest: digests[i], ObservedAt: observed}
		payload, err := draHistorySigningBytes(st)
		if err != nil {
			t.Fatal(err)
		}
		validUntil := now.Add(time.Hour)
		if expireHistory && i == 0 {
			validUntil = now.Add(6 * time.Second)
		}
		exec(`INSERT INTO public.dra_history_source_keys(tenant_id,provider_id,cluster_id,namespace,source_role,source_id,key_id,public_key,valid_from,valid_until) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, scope.TenantID, scope.ProviderID, scope.ClusterID, scope.Namespace, role, ids[i].SourceID, ids[i].KeyID, []byte(pub), now.Add(-time.Hour), validUntil)
		exec(`INSERT INTO public.dra_history_attestations(tenant_id,provider_id,cluster_id,namespace,delete_operation_id,source_role,source_id,key_id,content_digest,observed_at,signature) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, scope.TenantID, scope.ProviderID, scope.ClusterID, scope.Namespace, remove.ID, role, ids[i].SourceID, ids[i].KeyID, st.ContentDigest, st.ObservedAt, ed25519.Sign(priv, payload))
		if i == 0 {
			if err := probe(candidate, signed); !errors.Is(err, provider.ErrDRAReceiptSourceUntrusted) {
				t.Fatalf("singleton history: %v", err)
			}
		}
	}
	if err := probe(candidate, signed); !errors.Is(err, provider.ErrDRAReceiptNotRecorded) {
		t.Fatalf("missing recorded driver receipt: %v", err)
	}
	if commitRelease {
		if fresh, err := commitDRARelease(ctx, db, scope, ids, verifier, candidate, signed, now); fresh || !errors.Is(err, provider.ErrDRAReceiptNotRecorded) {
			t.Fatalf("writer accepted absent receipt: %v %v", fresh, err)
		}
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("ccp_dra_receipt_ingest", "dra-ingest-ci-only")
	journal, writerDB, err := provider.OpenRestrictedDRAUnprepareReceiptJournal(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer writerDB.Close()
	if fresh, err := journal.VerifyAndRecord(ctx, verifier, candidate, signed, now); err != nil || !fresh {
		t.Fatalf("record: %v %v", fresh, err)
	}
	if reuseDriver {
		if err := probe(candidate, signed); !errors.Is(err, provider.ErrDRAReceiptSourceUntrusted) {
			t.Fatalf("same driver key reused under another source identity: %v", err)
		}
		return
	}
	if expireHistory {
		// Hold the final driver key lock until the collector key expires.
		holder, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback()
		var keyID string
		if err := holder.QueryRowContext(ctx, `SELECT key_id FROM public.dra_unprepare_source_keys WHERE cluster_id=$1 AND source_id=$2 AND key_id=$3 FOR UPDATE`, scope.ClusterID, event.SourceID, event.KeyID).Scan(&keyID); err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		go func() { result <- probe(candidate, signed) }()
		// Wait until the test observes the collector lock held by preflight,
		// not merely until a wall-clock sleep happens to finish.
		locked := false
		for !locked && time.Now().Before(now.Add(5*time.Second)) {
			var got string
			err := db.QueryRowContext(ctx, `SELECT key_id FROM public.dra_history_source_keys WHERE tenant_id=$1 AND provider_id=$2 AND cluster_id=$3 AND namespace=$4 AND source_role=$5 AND source_id=$6 AND key_id=$7 FOR UPDATE NOWAIT`, scope.TenantID, scope.ProviderID, scope.ClusterID, scope.Namespace, DRAHistoryCollector, ids[0].SourceID, ids[0].KeyID).Scan(&got)
			var state interface{ SQLState() string }
			if errors.As(err, &state) && state.SQLState() == "55P03" {
				locked = true
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(10 * time.Millisecond)
		}
		if !locked {
			t.Fatal("preflight never acquired collector lock")
		}
		if _, err := holder.ExecContext(ctx, `SELECT pg_catalog.pg_sleep_until($1)`, now.Add(6*time.Second+100*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		if err := holder.Commit(); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-result:
			if !errors.Is(err, provider.ErrDRAReceiptSourceUntrusted) {
				t.Fatalf("collector expired during final lock wait: %v", err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return
	}
	if err := probe(candidate, signed); err != nil {
		t.Fatalf("three-source preflight: %v", err)
	}
	if commitRelease {
		// Rehydrate the exact immutable receipt through a fresh restricted
		// connection, as a restarted controller must do. The final writer
		// still correlates and independently checks all sources in its tx.
		if !t.Run("restart_receipt_readback", func(t *testing.T) {
			reopened, readDB, err := provider.OpenRestrictedDRAUnprepareReceiptJournal(ctx, u.String())
			if err != nil {
				t.Fatal(err)
			}
			defer readDB.Close()
			ref := provider.DRARecordedReceiptReference{
				TenantID: scope.TenantID, ProviderID: scope.ProviderID, AllocationID: allocation,
				ClusterID: scope.ClusterID, Namespace: scope.Namespace, SourceID: event.SourceID, EventID: event.EventID,
			}
			recovered, registered, dbTime, err := reopened.RecoverRecordedDRAUnprepare(ctx, ref)
			if err != nil {
				t.Fatal(err)
			}
			signed, verifier, now = recovered, registered, dbTime
		}) {
			t.FailNow()
		}
		testDRAReleaseCommit(t, ctx, db, writerDB, dsn, scope, ids, verifier, candidate, signed, now, ops)
		return
	}
	t.Run("stale_operation", func(t *testing.T) {
		bad := candidate
		bad.Create.Version--
		if err := probe(bad, signed); !errors.Is(err, postgres.ErrReleaseCommitFence) {
			t.Fatalf("stale operation: %v", err)
		}
	})
	t.Run("tampered_queue", func(t *testing.T) {
		bad := candidate
		bad.PriorQueue.Job.KueuePodSetAssignmentsJSON = `[{"name":"other"}]`
		if err := probe(bad, signed); !errors.Is(err, provider.ErrDRAReceiptSourceUntrusted) {
			t.Fatalf("tampered queue: %v", err)
		}
	})
	t.Run("tampered_driver", func(t *testing.T) {
		bad := signed
		bad.Signature = append([]byte(nil), signed.Signature...)
		bad.Signature[0] ^= 1
		if err := probe(candidate, bad); !errors.Is(err, provider.ErrUncorrelatedDRAUnprepare) {
			t.Fatalf("tampered driver: %v", err)
		}
	})
	t.Run("revoked_collector", func(t *testing.T) {
		exec(`INSERT INTO public.dra_history_source_revocations(tenant_id,provider_id,cluster_id,namespace,source_role,source_id,key_id,reason) VALUES ($1,$2,$3,$4,$5,$6,$7,'fixture')`, scope.TenantID, scope.ProviderID, scope.ClusterID, scope.Namespace, DRAHistoryCollector, ids[0].SourceID, ids[0].KeyID)
		if err := probe(candidate, signed); !errors.Is(err, provider.ErrDRAReceiptSourceUntrusted) {
			t.Fatalf("revoked collector: %v", err)
		}
	})
	var a, w string
	if err := db.QueryRowContext(ctx, `SELECT a.phase,w.observed_phase FROM public.compute_allocations a JOIN public.compute_workloads w USING(tenant_id,workload_id) WHERE a.tenant_id=$1 AND a.allocation_id=$2`, scope.TenantID, allocation).Scan(&a, &w); err != nil || a != "RELEASING" || w != "RELEASING" {
		t.Fatalf("unexpected mutation %q/%q: %v", a, w, err)
	}
}

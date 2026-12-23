package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// This opt-in fixture writes one suspended Job into a DISPOSABLE control
// plane without nodes or controllers. No user job or physical resource runs.
// The test drives the adapter, not a production authorization/dispatch route.
func TestBoundedBatchJobRealDependencies(t *testing.T) {
	dsn := os.Getenv("CCP_PREVIEW_CI_DSN")
	if dsn == "" || os.Getenv("CCP_BATCH_WRITER_TOKEN") == "" {
		t.Skip("requires the isolated batch adapter harness")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ccp_preview_ci" || u.User == nil || u.User.Username() != "agent" {
		t.Fatal("expected disposable DB")
	}
	api, err := url.Parse(os.Getenv("CCP_REAL_ROUTE_API"))
	if err != nil || api.Scheme != "https" || api.Hostname() != "127.0.0.1" {
		t.Fatal("expected isolated API")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	p := acceptanceFixture(t, "tenant-batch-"+randomSuffix(t), "request-"+randomSuffix(t), "unused", "event-batch-"+randomSuffix(t))
	p.Workload.NormalizedRequest = json.RawMessage(`{"api_version":"compute.platform/v1","project_id":"project-int-1","owner_ref":{"service":"agent-runtime","resource_type":"run","resource_id":"run-int-1"},"resources":{"cpu":"2","memory":"4Gi","accelerators":[{"vendor":"nvidia","model":"H100","count":2}]}}`)
	p.Workload.RequestDigest = testDigest(p.Workload.NormalizedRequest)
	p.Caller = AcceptedCaller{Subject: "spiffe://cluster.local/ns/agent-runtime/sa/batch-test", RequestDigest: p.Workload.RequestDigest}
	p.Operation.IdempotencyKey = CreateOperationIdempotencyKey(p.Workload.TenantID, p.Workload.IdempotencyKey)
	p.Operation.RequestDigest, err = CreateOperationIntentDigest(p.Workload.RequestDigest)
	if err != nil {
		t.Fatal(err)
	}
	policy := provider.JobPreviewPolicy{TenantID: p.Workload.TenantID, ProjectID: p.Workload.ProjectID, PoolID: p.PoolID, ProviderID: p.ProviderID,
		Image: os.Getenv("CCP_PREVIEW_IMAGE"), ClassID: "gpu-batch", ClassRevision: "v1", ServiceAccount: "batch-preview", MaxCPUMilli: 2000, MaxMemoryBytes: 4 << 30, MaxAccelerators: 2, MaxDurationSeconds: 900,
		Route:       provider.KueueQueueRoutePin{ClusterNamespaceUID: os.Getenv("CCP_REAL_ROUTE_ANCHOR"), Namespace: "ccp-route-test", NamespaceUID: os.Getenv("CCP_REAL_ROUTE_NS"), LocalQueueName: "ccp-route-lq", LocalQueueUID: os.Getenv("CCP_REAL_ROUTE_LQ"), ClusterQueueName: "ccp-route-cq", ClusterQueueUID: os.Getenv("CCP_REAL_ROUTE_CQ"), FlavorName: "ccp-route-flavor", FlavorUID: os.Getenv("CCP_REAL_ROUTE_FLAVOR")},
		Accelerator: &provider.JobPreviewAcceleratorMapping{Vendor: "nvidia", Model: "H100", ResourceName: "preview.ccp.example/gpu"}}
	digest, err := provider.BoundedBatchCapabilityDigest(policy)
	if err != nil {
		t.Fatal(err)
	}
	reg := providerRegistrationFixture(t)
	reg.ProviderID = p.ProviderID
	reg.CapabilityDigest = digest
	if _, created, err := repo.RegisterProvider(ctx, reg); err != nil || !created {
		t.Fatalf("registration %t %v", created, err)
	}
	if _, created, err := repo.AcceptWorkload(ctx, p); err != nil || !created {
		t.Fatalf("acceptance %t %v", created, err)
	}
	reader, err := provider.NewServiceAccountKueueV1Beta2QueueCandidate(api.String(), os.Getenv("CCP_REAL_ROUTE_CA"), os.Getenv("CCP_REAL_ROUTE_TOKEN"))
	if err != nil {
		t.Fatal(err)
	}
	route, err := reader.ReadRouteCandidate(ctx, policy.Route)
	if err != nil {
		t.Fatal(err)
	}
	prepare := func(class provider.JobPreviewPolicy) (provider.BoundedBatchCandidate, error) {
		return repo.PrepareAcceptedBoundedBatchCandidate(ctx, p.Workload.TenantID, p.OperationEventID, class, route)
	}
	changed := policy
	changed.MaxDurationSeconds++
	if _, err := prepare(changed); !errors.Is(err, provider.ErrJobPreviewUnavailable) {
		t.Fatalf("changed registered class accepted: %v", err)
	}
	batch, err := prepare(policy)
	if err != nil {
		t.Fatal(err)
	}
	req := batch.Request()
	makeAdapter := func() (*provider.KueueJobAdapter, *sql.DB) {
		t.Helper()
		binding, bdb, err := provider.OpenDurablePostgresKueueJobBindingStore(ctx, os.Getenv("CCP_BATCH_BINDING_DSN"))
		if err != nil {
			t.Fatal(err)
		}
		adapter, err := provider.NewServiceAccountBoundedBatchJobAdapterCandidate(api.String(), os.Getenv("CCP_REAL_ROUTE_CA"), os.Getenv("CCP_BATCH_WRITER_TOKEN"), binding, batch, reader)
		if err != nil {
			bdb.Close()
			t.Fatal(err)
		}
		return adapter, bdb
	}
	a, bdb := makeAdapter()
	// The writer itself has no route-reader grant. An unavailable independent
	// observer must prevent the very first POST, even for a prepared intent.
	forbiddenReader, err := provider.NewServiceAccountKueueV1Beta2QueueCandidate(api.String(), os.Getenv("CCP_REAL_ROUTE_CA"), os.Getenv("CCP_BATCH_WRITER_TOKEN"))
	if err != nil {
		t.Fatal(err)
	}
	untrusted, err := provider.NewServiceAccountBoundedBatchJobAdapterCandidate(api.String(), os.Getenv("CCP_REAL_ROUTE_CA"), os.Getenv("CCP_BATCH_WRITER_TOKEN"), provider.NewMemoryKueueJobBindingStore(), batch, forbiddenReader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := untrusted.Apply(ctx, req); !errors.Is(err, provider.ErrJobPreviewUnavailable) {
		t.Fatalf("route privilege drift was not denied: %v", err)
	}
	wrong := req
	wrong.RequestDigest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if _, err := a.Apply(ctx, wrong); !errors.Is(err, provider.ErrOperationConflict) {
		t.Fatalf("wrong request accepted: %v", err)
	}
	// The disposable fixture is the authorized test operator. Use the real
	// journal transitions; this does not mount a production effect route.
	leased, err := repo.ClaimOperation(ctx, req.TenantID, req.OperationID, 1, "test-operator", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	started, err := repo.StartOperation(ctx, req.TenantID, req.OperationID, leased.Version, "test-operator", leased.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Apply(ctx, req); err != nil {
		t.Fatalf("create %v", err)
	}
	obs, err := a.Inspect(ctx, req)
	if err != nil || obs.Result != operation.ResourcePresent || obs.ResourceUID == "" {
		t.Fatalf("inspect %+v %v", obs, err)
	}
	t.Logf("actual suspended Job created UID=%s; object observed, not allocation ready", obs.ResourceUID)
	// A simulated missing receipt against the SAME real Job cannot adopt it
	// based on its name, annotations or even exact class content.
	unbound, err := provider.NewServiceAccountBoundedBatchJobAdapterCandidate(api.String(), os.Getenv("CCP_REAL_ROUTE_CA"), os.Getenv("CCP_BATCH_WRITER_TOKEN"), provider.NewMemoryKueueJobBindingStore(), batch, reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unbound.Apply(ctx, req); !errors.Is(err, provider.ErrAcknowledgementLost) {
		t.Fatalf("lost-pinned-UID replay: %v", err)
	}
	unknown, err := unbound.Inspect(ctx, req)
	if err != nil || unknown.Result != operation.OperationInProgress || unknown.ResourceUID != "" {
		t.Fatalf("unbound inspection %+v %v", unknown, err)
	}
	// Once the effect was started, a reopened process must reconstruct for
	// inspection, not prepare another CREATE from the same accepted event.
	lost, err := repo.MarkOperationUnknown(ctx, req.TenantID, req.OperationID, started.Version, "test-operator", started.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	bdb.Close()
	if _, err := prepare(policy); !errors.Is(err, operation.ErrStale) {
		t.Fatalf("new creation from UNKNOWN: %v", err)
	}
	batch, err = repo.PrepareHistoricalBoundedBatchCandidate(ctx, p.Workload.TenantID, p.OperationEventID, policy)
	if err != nil {
		t.Fatal(err)
	}
	restarted, bdb := makeAdapter()
	defer bdb.Close()
	if _, err := restarted.Apply(ctx, req); !errors.Is(err, provider.ErrOperationConflict) {
		t.Fatalf("historical CREATE replay: %v", err)
	}
	claim, err := repo.BeginOperationReconciliation(ctx, req.TenantID, req.OperationID, lost.Version, "", 0, "test-reconciler", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := restarted.Inspect(ctx, req)
	if err != nil || replayed.ResourceUID != obs.ResourceUID {
		t.Fatalf("recovered UID %+v %v", replayed, err)
	}
	record := func(o operation.Operation, obs operation.Observation) operation.Operation {
		t.Helper()
		ev := InspectionEvidence{ObservationID: "inspection-" + o.ID, EventID: "event-reconciled-" + o.ID, CorrelationID: "test-correlation", Source: reg.AdapterSource, AdapterVersion: reg.AdapterVersion, Observation: obs}
		got, err := repo.ReconcileOperation(ctx, o.TenantID, o.ID, o.Version, "test-reconciler", o.FenceToken, ev)
		if err != nil || got.Status != operation.Succeeded {
			t.Fatalf("reconcile %+v %v", got, err)
		}
		return got
	}
	succeeded := record(claim, replayed)
	if succeeded.ProviderResourceUID != obs.ResourceUID {
		t.Fatal("wrong durable UID")
	}
	// Reconstruct after success even if provider drain has since started.
	if _, err := repo.BeginProviderDrain(ctx, p.ProviderID, 1, "TEST_DRAIN"); err != nil {
		t.Fatal(err)
	}
	batch, err = repo.PrepareHistoricalBoundedBatchCandidate(ctx, p.Workload.TenantID, p.OperationEventID, policy)
	if err != nil {
		t.Fatal(err)
	}
	bdb.Close()
	restarted, bdb = makeAdapter()
	defer bdb.Close()
	delOp := operation.Operation{ID: "delete-" + req.OperationID, TenantID: req.TenantID, WorkloadID: req.WorkloadID, ProviderID: req.ProviderID, Generation: 2, Version: 1, Kind: operation.Delete, Status: operation.Pending, TargetResourceID: obs.ResourceID, TargetResourceUID: obs.ResourceUID}
	delParams := AcceptWorkloadDeleteParams{RequestKey: "test-delete-" + req.OperationID, Caller: AcceptedCaller{Subject: p.Caller.Subject}, Scope: WorkloadDeleteScope{ProjectID: p.Workload.ProjectID, OwnerService: p.Workload.OwnerService, OwnerResourceType: p.Workload.OwnerResourceType, OwnerResourceID: p.Workload.OwnerResourceID}, CreateOperationID: req.OperationID, WorkloadEventID: "event-workload-delete-" + req.OperationID, OperationEventID: "event-operation-delete-" + req.OperationID, CorrelationID: "test-delete-correlation", Operation: delOp}
	delParams.Operation.IdempotencyKey = DeleteOperationIdempotencyKey(req.TenantID, delParams.RequestKey)
	delParams.Caller.RequestDigest, err = scopedDeleteRequestDigest(delParams.Scope, delParams.Operation)
	if err != nil {
		t.Fatal(err)
	}
	delParams.Operation.RequestDigest, err = DeleteOperationIntentDigest(delParams.Caller.RequestDigest, succeeded)
	if err != nil {
		t.Fatal(err)
	}
	delOp, created, err := repo.AcceptWorkloadDelete(ctx, delParams)
	if err != nil || !created {
		t.Fatalf("accept DELETE %t %v", created, err)
	}
	del := acceptedBatchRequest(delOp)
	badDel := del
	badDel.TargetResourceUID = "wrong-uid"
	if _, err := restarted.Apply(ctx, badDel); !errors.Is(err, provider.ErrOperationConflict) {
		t.Fatalf("wrong UID accepted: %v", err)
	}
	leased, err = repo.ClaimAcceptedDelete(ctx, del.TenantID, del.OperationID, delParams.OperationEventID, delOp.Version, "test-operator", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	started, err = repo.StartAcceptedDelete(ctx, del.TenantID, del.OperationID, delParams.OperationEventID, leased.Version, "test-operator", leased.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Apply(ctx, del); err != nil {
		t.Fatalf("delete %v", err)
	}
	lost, err = repo.MarkOperationUnknown(ctx, del.TenantID, del.OperationID, started.Version, "test-operator", started.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	bdb.Close()
	// Fresh process reconstructs after workload desired generation advanced.
	batch, err = repo.PrepareHistoricalBoundedBatchCandidate(ctx, p.Workload.TenantID, p.OperationEventID, policy)
	if err != nil {
		t.Fatal(err)
	}
	again, bdb := makeAdapter()
	defer bdb.Close()
	claim, err = repo.BeginOperationReconciliation(ctx, del.TenantID, del.OperationID, lost.Version, "", 0, "test-reconciler", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	absent, err := again.Inspect(ctx, del)
	if err != nil || absent.Result != operation.TargetAbsent || absent.TargetResourceUID != obs.ResourceUID {
		t.Fatalf("absence %+v %v", absent, err)
	}
	deleted := record(claim, absent)
	if _, err := again.Apply(ctx, del); err != nil {
		t.Fatalf("tombstone replay %v", err)
	}
	absent, err = again.Inspect(ctx, del)
	if err != nil || absent.Result != operation.TargetAbsent {
		t.Fatalf("post-restart absence %+v %v", absent, err)
	}
	var phase string
	if err := db.QueryRowContext(ctx, "SELECT phase FROM public.compute_allocations WHERE allocation_id=$1", p.AllocationID).Scan(&phase); err != nil || phase != "RELEASING" {
		t.Fatalf("Job absence must not claim resource release: %s %v", phase, err)
	}
	if deleted.Status != operation.Succeeded {
		t.Fatal("DELETE not durably reconciled")
	}
	t.Log("actual journal CREATE UNKNOWN -> SUCCEEDED and accepted DELETE UNKNOWN -> SUCCEEDED survived independent binding connections; Allocation remains RELEASING; no nodes or controllers")
}

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/recovery"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// Disposable kind proof for a dropped watch: one queued Job is submitted,
// CCP exits, and a later process rebuilds only from an API re-list plus the
// durable binding and operation journal. This file does not create Workload
// custom resources, mount an HTTP handler, or decide Allocation RELEASED.
const (
	relistCreateID   = "ccp-kind-relist-create"
	relistDeleteID   = "ccp-kind-relist-delete"
	relistSuccessor  = "ccp-kind-relist-successor"
	relistProvider   = "kueue-relist"
	relistSource     = "kubernetes-https-readonly-unattested"
	relistVersion    = "kueue-v1beta1-single-pod-v1"
	relistCapability = "sha256:c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"
	relistWorkload   = "workload-relist"
	relistAllocation = "allocation-kind-relist"
)

func relistCreateRequest() provider.Request {
	return provider.Request{
		OperationID: relistCreateID, TenantID: "tenant-a",
		WorkloadID: relistWorkload, ProviderID: relistProvider,
		IdempotencyKey:    "ccp-kind-relist-create-key",
		RequestDigest:     "sha256:" + strings.Repeat("31", 32),
		DesiredGeneration: 1, Kind: operation.Create,
	}
}

func relistDeleteRequest(resourceID, uid string) provider.Request {
	req := relistCreateRequest()
	req.Kind = operation.Delete
	req.DesiredGeneration++
	req.OperationID = relistDeleteID
	req.IdempotencyKey = "ccp-kind-relist-delete-key"
	req.RequestDigest = "sha256:" + strings.Repeat("32", 32)
	req.TargetResourceID = resourceID
	req.TargetResourceUID = uid
	return req
}

func relistSuccessorRequest(resourceID, uid string) provider.Request {
	req := relistDeleteRequest(resourceID, uid)
	req.OperationID = relistSuccessor
	req.IdempotencyKey = "ccp-kind-relist-successor-key"
	req.RequestDigest = "sha256:" + strings.Repeat("33", 32)
	return req
}

func parseRelistArgs(args []string) (string, error) {
	switch {
	case len(args) == 2 && args[0] == "relist" && (args[1] == "record" || args[1] == "window" || args[1] == "converge" || args[1] == "recover-create" || args[1] == "accept-delete" || args[1] == "recover-delete" || args[1] == "recover-successor"):
		return args[1], nil
	case len(args) == 3 && args[0] == "relist" && (args[1] == "delete" || args[1] == "successor") && args[2] == "--hold":
		return args[1], nil
	default:
		return "", errors.New("relist phase is not one of record, window, converge, recover-create, accept-delete, delete --hold, recover-delete, successor --hold, recover-successor")
	}
}

type relistReport struct {
	Phase                        string `json:"phase"`
	Projection                   string `json:"projection"`
	Stage                        string `json:"stage"`
	Inconclusive                 bool   `json:"inconclusive"`
	Result                       string `json:"result"`
	ReasonCode                   string `json:"reason_code"`
	Status                       string `json:"status"`
	QuotaReserved                bool   `json:"quota_reserved"`
	Admitted                     bool   `json:"admitted"`
	ClusterQueue                 string `json:"cluster_queue"`
	WorkloadNamespace            string `json:"workload_namespace"`
	WorkloadName                 string `json:"workload_name"`
	WorkloadUID                  string `json:"workload_uid"`
	WorkloadResourceVersion      string `json:"workload_resource_version"`
	JobUID                       string `json:"job_uid"`
	JobName                      string `json:"job_name"`
	JobResourceVersion           string `json:"job_resource_version"`
	PodUID                       string `json:"pod_uid"`
	PodResourceVersion           string `json:"pod_resource_version"`
	PodScheduled                 bool   `json:"pod_scheduled"`
	NodeName                     string `json:"node_name"`
	TargetUID                    string `json:"target_uid"`
	PriorWorkloadResourceVersion string `json:"prior_workload_resource_version"`
	PriorJobResourceVersion      string `json:"prior_job_resource_version"`
	ReadSequence                 uint64 `json:"read_sequence"`
	PriorReadSequence            uint64 `json:"prior_read_sequence"`
	Attempts                     int    `json:"attempts"`
	StaleRejected                bool   `json:"stale_rejected"`
	CrossRejected                bool   `json:"cross_rejected"`
	Deduped                      bool   `json:"deduped"`
	KeptStale                    bool   `json:"kept_stale"`
	PinDurable                   bool   `json:"pin_durable"`
	TombstoneDurable             bool   `json:"tombstone_durable"`
	Acknowledged                 bool   `json:"acknowledged"`
	AbsenceObserved              bool   `json:"absence_observed"`
	SweepRecovered               bool   `json:"sweep_recovered"`
	Allocated                    bool   `json:"allocated"`
	Active                       bool   `json:"active"`
	Ready                        bool   `json:"ready"`
	Costable                     bool   `json:"costable"`
	Released                     bool   `json:"released"`
	ReleaseAttested              bool   `json:"release_attested"`
	OperationID                  string `json:"operation_id"`
	ControllerRestart            bool   `json:"controller_restart"`
	AllocationID                 string `json:"allocation_id,omitempty"`
	AllocationPhase              string `json:"allocation_phase,omitempty"`
}

func relistInactive(r relistReport) bool {
	return !r.Allocated && !r.Active && !r.Ready && !r.Costable && !r.Released && !r.ReleaseAttested && !r.KeptStale
}

func reportFromRelist(phase string, p provider.RelistProjection, attempts int) relistReport {
	return relistReport{
		Phase: phase, Projection: p.Phase, Stage: string(p.Stage), Inconclusive: p.Inconclusive,
		QuotaReserved: p.QuotaReserved, Admitted: p.Admitted, ClusterQueue: p.ClusterQueue,
		WorkloadNamespace: p.WorkloadNamespace, WorkloadName: p.WorkloadName,
		WorkloadUID: p.WorkloadUID, WorkloadResourceVersion: p.WorkloadResourceVersion,
		JobUID: p.JobUID, JobName: p.JobName, JobResourceVersion: p.JobResourceVersion,
		PodUID: p.PodUID, PodResourceVersion: p.PodResourceVersion,
		PodScheduled: p.PodScheduled, NodeName: p.NodeName, Attempts: attempts,
		ReadSequence: p.ReadSequence, OperationID: relistCreateID,
	}
}

func projectionFromRelistReport(r relistReport) (provider.RelistProjection, error) {
	p := provider.RelistProjection{
		Phase: r.Projection, Stage: provider.KueueObservationStage(r.Stage), Inconclusive: r.Inconclusive,
		QuotaReserved: r.QuotaReserved, Admitted: r.Admitted, ClusterQueue: r.ClusterQueue,
		WorkloadNamespace: r.WorkloadNamespace, WorkloadName: r.WorkloadName,
		WorkloadUID: r.WorkloadUID, WorkloadResourceVersion: r.WorkloadResourceVersion,
		JobNamespace: smokeNamespace, JobName: r.JobName, JobUID: r.JobUID,
		JobResourceVersion: r.JobResourceVersion, PodUID: r.PodUID,
		PodResourceVersion: r.PodResourceVersion, PodScheduled: r.PodScheduled, NodeName: r.NodeName,
		ReadSequence: r.ReadSequence,
	}
	if _, err := provider.AdvanceRelistFence(provider.RelistFence{}, p); err != nil {
		return provider.RelistProjection{}, err
	}
	return p, nil
}

func openRelistJournal(getenv func(string) string) (*sql.DB, error) {
	if err := requireDisposableSmoke(getenv); err != nil {
		return nil, err
	}
	dsn := strings.TrimSpace(getenv("CCP_KUEUE_JOURNAL_DSN"))
	binding := strings.TrimSpace(getenv("CCP_KUEUE_BINDING_DSN"))
	if dsn == "" {
		return nil, errors.New("CCP_KUEUE_JOURNAL_DSN is empty")
	}
	if binding == "" {
		return nil, errEmptyBindingDSN
	}
	if dsn == binding {
		return nil, errors.New("journal DSN must not be the restricted binding login")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(2)
	return db, nil
}

// The disposable DELETE executor never receives the acceptance journal login.
func openRelistDeleteWorker(getenv func(string) string) (*sql.DB, error) {
	if err := requireDisposableSmoke(getenv); err != nil {
		return nil, err
	}
	if strings.TrimSpace(getenv("CCP_KUEUE_JOURNAL_DSN")) != "" {
		return nil, errors.New("DELETE worker must not receive the acceptance journal DSN")
	}
	dsn := strings.TrimSpace(getenv("CCP_KUEUE_DELETE_WORKER_DSN"))
	if dsn == "" || dsn == strings.TrimSpace(getenv("CCP_KUEUE_BINDING_DSN")) {
		return nil, errors.New("DELETE worker requires a separate database login")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, errors.New("invalid DELETE worker DSN")
	}
	db.SetMaxOpenConns(2)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var restricted bool
	var tenant sql.NullString
	err = db.QueryRowContext(ctx, `SELECT current_user=session_user AND rolcanlogin
		AND NOT (rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls)
		AND pg_has_role(current_user,'ccp_delete_worker','USAGE'),
		public.compute_delete_worker_tenant()
		FROM pg_catalog.pg_roles WHERE rolname=current_user`).Scan(&restricted, &tenant)
	if err != nil || !restricted || !tenant.Valid || tenant.String != relistCreateRequest().TenantID {
		_ = db.Close()
		return nil, errors.New("DELETE worker login is not restricted and mapped to the expected tenant")
	}
	return db, nil
}

func relistProviderRegistration() postgres.ProviderRegistration {
	return postgres.ProviderRegistration{
		ProviderID: relistProvider, ClusterScope: smokeNamespace,
		AdapterSource: relistSource, AdapterVersion: relistVersion,
		CapabilityDigest: relistCapability,
	}
}

func ensureRelistProvider(ctx context.Context, repo *postgres.Repository) error {
	registration, _, err := repo.RegisterProvider(ctx, relistProviderRegistration())
	if err != nil {
		return err
	}
	want := relistProviderRegistration()
	if registration.ProviderID != want.ProviderID || registration.ClusterScope != want.ClusterScope ||
		registration.AdapterSource != want.AdapterSource || registration.AdapterVersion != want.AdapterVersion ||
		registration.CapabilityDigest != want.CapabilityDigest {
		return errors.New("relist provider fingerprint mismatch")
	}
	return nil
}

func relistAcceptanceParams() (postgres.AcceptWorkloadParams, error) {
	req := relistCreateRequest()
	normalized := json.RawMessage(`{"project_id":"project-relist","workload_id":"` + relistWorkload + `","resources":{"cpu":"100m","memory":"32Mi"}}`)
	digest, err := postgres.DigestRequest(normalized)
	if err != nil {
		return postgres.AcceptWorkloadParams{}, err
	}
	return postgres.AcceptWorkloadParams{
		Workload: postgres.CreateWorkloadParams{
			WorkloadID: req.WorkloadID, TenantID: req.TenantID, ProjectID: "project-relist",
			OwnerService: "agent-runtime", OwnerResourceType: "run", OwnerResourceID: "run-" + relistWorkload,
			NormalizedRequest: normalized, RequestDigest: digest,
			IdempotencyKey: "workload-relist-idem", EventID: "workload-relist-event",
			CorrelationID: "kind-relist",
		},
		AllocationID: relistAllocation, ProviderID: req.ProviderID, PoolID: admissionLocalQueue,
		Operation: operation.Operation{
			ID: req.OperationID, TenantID: req.TenantID, WorkloadID: req.WorkloadID,
			AllocationID: relistAllocation, ProviderID: req.ProviderID,
			IdempotencyKey: req.IdempotencyKey, RequestDigest: req.RequestDigest,
			Generation: req.DesiredGeneration, Version: 1, Kind: operation.Create, Status: operation.Pending,
		},
		OperationEventID: "operation-" + req.OperationID,
	}, nil
}

// submitRelistCreate is a single-shot disposable acceptance/dispatch fixture.
// No Provider.Apply is permitted until the composite acceptance and IN_FLIGHT
// lease are committed. Existing acceptance is never a new mutation permit.
// Even a lost ACK leaves UNKNOWN (or an expiring lease if persistence fails);
// recovery must Inspect, not re-Apply. This is not a production dispatcher.
func submitRelistCreate(ctx context.Context, repo *postgres.Repository, adapter provider.Adapter, p postgres.AcceptWorkloadParams) (provider.Request, operation.Operation, error) {
	accepted, created, err := repo.AcceptWorkload(ctx, p)
	if err != nil {
		return provider.Request{}, operation.Operation{}, err
	}
	if !created {
		return provider.Request{}, operation.Operation{}, errors.New("relist acceptance already exists; no new mutation permitted")
	}
	pending := accepted.Operation
	claimed, err := repo.ClaimOperation(ctx, pending.TenantID, pending.ID, pending.Version, "relist-writer", time.Minute)
	if err != nil {
		return provider.Request{}, operation.Operation{}, err
	}
	started, err := repo.StartOperation(ctx, claimed.TenantID, claimed.ID, claimed.Version, "relist-writer", claimed.FenceToken)
	if err != nil {
		return provider.Request{}, operation.Operation{}, err
	}
	req := provider.Request{
		OperationID: started.ID, TenantID: started.TenantID, WorkloadID: started.WorkloadID,
		ProviderID: started.ProviderID, IdempotencyKey: started.IdempotencyKey, RequestDigest: started.RequestDigest,
		DesiredGeneration: started.Generation, Kind: started.Kind,
	}
	ack, applyErr := adapter.Apply(ctx, req)
	if applyErr == nil && (ack.OperationID != req.OperationID || ack.RequestDigest != req.RequestDigest) {
		applyErr = errors.New("relist create acknowledgement identity mismatch")
	}
	unknown, unknownErr := repo.MarkOperationUnknown(ctx, started.TenantID, started.ID, started.Version, "relist-writer", started.FenceToken)
	if unknownErr != nil {
		return req, operation.Operation{}, errors.Join(applyErr, unknownErr)
	}
	if unknown.Status != operation.Unknown || unknown.ProviderResourceUID != "" {
		return req, unknown, errors.New("relist create was not durably UNKNOWN")
	}
	return req, unknown, applyErr
}

func relistWorker(repo *postgres.Repository, adapter provider.Adapter) (*recovery.Worker, error) {
	return recovery.NewWorker(repo, map[string]recovery.RegisteredProvider{
		relistProvider: {
			Adapter:          journalReadOnly{Adapter: adapter},
			ClusterScope:     smokeNamespace,
			Source:           relistSource,
			AdapterVersion:   relistVersion,
			CapabilityDigest: relistCapability,
		},
	})
}

func loadRelistPin(store *provider.PostgresKueueJobBindingStore) (provider.KueueCreatePin, error) {
	pin, ok, err := store.GetCreatePin(smokeNamespace, relistCreateRequest())
	if err != nil {
		return provider.KueueCreatePin{}, err
	}
	if !ok || pin.UID == "" || pin.Name == "" {
		return provider.KueueCreatePin{}, errors.New("relist create pin is not stored")
	}
	return pin, nil
}

func relistRead(ctx context.Context, adapter *provider.KueueJobAdapter) func() (provider.KueueJobEvidence, error) {
	req := relistCreateRequest()
	return func() (provider.KueueJobEvidence, error) {
		collected, err := adapter.CollectCreate(ctx, req)
		if err != nil {
			select {
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
			return provider.KueueJobEvidence{}, err
		}
		return collected.Evidence, nil
	}
}

func relistRecord(getenv func(string) string, out io.Writer) error {
	adapter, err := openQueuedBindingAdapter(getenv, admissionLocalQueue)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	journal, err := openRelistJournal(getenv)
	if err != nil {
		return err
	}
	defer func() { _ = journal.Close() }()
	repo, err := postgres.NewRepository(journal)
	if err != nil {
		return err
	}
	if err := ensureRelistProvider(ctx, repo); err != nil {
		return err
	}
	params, err := relistAcceptanceParams()
	if err != nil {
		return err
	}
	req, unknown, err := submitRelistCreate(ctx, repo, adapter, params)
	if err != nil {
		return fmt.Errorf("queued relist create: %w", err)
	}
	if req != relistCreateRequest() {
		return errors.New("durable relist request differs from fixture identity")
	}
	var projected provider.RelistProjection
	attempts := 0
	for {
		attempts++
		evidence, err := relistRead(ctx, adapter)()
		if err != nil && !retryableAdmissionRead(err) {
			return err
		}
		if err == nil {
			got, perr := provider.ProjectRelistSnapshot(evidence)
			if perr == nil && got.JobUID != "" && got.WorkloadUID != "" && got.WorkloadResourceVersion != "" &&
				got.JobResourceVersion != "" && !got.Released && !got.Ready {
				got.ReadSequence = uint64(attempts)
				projected = got
				break
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("relist observation was not recorded: %w", ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
	present, err := stableJobObservation(ctx, func(ctx context.Context) (operation.Observation, error) {
		return adapter.Inspect(ctx, req)
	})
	if err != nil || present.Result != operation.ResourcePresent || present.ResourceUID != projected.JobUID {
		return fmt.Errorf("recorded job was not pinned: %+v: %w", present, err)
	}
	db, store, err := openAdmissionPinStore(getenv)
	if err != nil {
		return err
	}
	pin, err := loadRelistPin(store)
	_ = db.Close()
	if err != nil || pin.UID != projected.JobUID || pin.Name != projected.JobName {
		return fmt.Errorf("binding pin does not match the recorded job: %+v: %w", pin, err)
	}
	details, err := repo.GetWorkloadDetails(ctx, req.TenantID, req.WorkloadID)
	if err != nil || len(details.Allocations) != 1 || len(details.Operations) != 1 ||
		details.Allocations[0].AllocationID != unknown.AllocationID || details.Allocations[0].Phase != "PENDING" ||
		details.Operations[0].ID != unknown.ID || details.Operations[0].Status != operation.Unknown ||
		details.Workload.ObservedPhase != "ACCEPTED" {
		return fmt.Errorf("missing durable accepted Workload projection: %v", err)
	}
	report := reportFromRelist("record", projected, attempts)
	report.Result = string(present.Result)
	report.Status = string(unknown.Status)
	report.AllocationID = unknown.AllocationID
	report.AllocationPhase = details.Allocations[0].Phase
	report.PinDurable = true
	report.OperationID = req.OperationID
	if !relistInactive(report) || (report.Projection != "NOT_READY" && report.Projection != "UNKNOWN") {
		return errors.New("recorded relist observation was promoted")
	}
	return writeDurable(out, report)
}

func relistWindow(getenv func(string) string, out io.Writer) error {
	adapter, err := openQueuedBindingAdapter(getenv, admissionLocalQueue)
	if err != nil {
		return err
	}
	db, store, err := openAdmissionPinStore(getenv)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	pin, err := loadRelistPin(store)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	fence, attempts, err := provider.ConvergeRelist(provider.RelistAttemptLimit, pin.UID, 0, relistRead(ctx, adapter))
	report := relistReport{
		Phase: "window", JobUID: pin.UID, JobName: pin.Name, Attempts: attempts,
		OperationID: relistCreateID, ControllerRestart: getenv("CCP_KUEUE_RELIST_RESTART") == "1",
		PinDurable: true, Projection: "UNKNOWN", Inconclusive: true, Status: string(operation.Unknown),
	}
	if err != nil {
		if errors.Is(err, provider.ErrCrossKueueRelist) || !errors.Is(err, provider.ErrRelistInconclusive) {
			return err
		}
		if !relistInactive(report) {
			return errors.New("restart window released the job")
		}
		return writeDurable(out, report)
	}
	if fence.JobUID != pin.UID || (fence.Phase != "NOT_READY" && fence.Phase != "UNKNOWN") {
		return fmt.Errorf("restart window fenced the wrong object: %+v", fence)
	}
	report.Projection = fence.Phase
	report.Inconclusive = fence.Phase == "UNKNOWN"
	report.WorkloadUID = fence.WorkloadUID
	report.WorkloadResourceVersion = fence.WorkloadResourceVersion
	report.JobResourceVersion = fence.JobResourceVersion
	report.PodUID = fence.PodUID
	report.PodResourceVersion = fence.PodResourceVersion
	report.Admitted = fence.Phase == "NOT_READY"
	report.QuotaReserved = fence.Phase == "NOT_READY"
	if !relistInactive(report) {
		return errors.New("controller restart produced a ready or released projection")
	}
	return writeDurable(out, report)
}

func readRelistPrior(getenv func(string) string) (relistReport, provider.RelistProjection, error) {
	path := strings.TrimSpace(getenv("CCP_KUEUE_RELIST_PRIOR"))
	if path == "" {
		return relistReport{}, provider.RelistProjection{}, errors.New("recorded observation file is missing")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return relistReport{}, provider.RelistProjection{}, fmt.Errorf("read recorded observation: %w", err)
	}
	var prior relistReport
	if json.Unmarshal(raw, &prior) != nil || prior.Phase != "record" || prior.JobUID == "" || prior.WorkloadUID == "" {
		return relistReport{}, provider.RelistProjection{}, errors.New("recorded observation is not the relist record")
	}
	projected, err := projectionFromRelistReport(prior)
	if err != nil {
		return relistReport{}, provider.RelistProjection{}, fmt.Errorf("recorded observation is not a fenceable snapshot: %w", err)
	}
	return prior, projected, nil
}

func relistConverge(getenv func(string) string, out io.Writer) error {
	priorReport, prior, err := readRelistPrior(getenv)
	if err != nil {
		return err
	}
	adapter, err := openQueuedBindingAdapter(getenv, admissionLocalQueue)
	if err != nil {
		return err
	}
	pins, store, err := openAdmissionPinStore(getenv)
	if err != nil {
		return err
	}
	defer func() { _ = pins.Close() }()
	pin, err := loadRelistPin(store)
	if err != nil {
		return err
	}
	if pin.UID != prior.JobUID || priorReport.OperationID != relistCreateID {
		return errors.New("binding pin is not the recorded job uid")
	}
	journal, err := openRelistJournal(getenv)
	if err != nil {
		return err
	}
	defer func() { _ = journal.Close() }()
	repo, err := postgres.NewRepository(journal)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	recorded, err := repo.GetOperation(ctx, relistCreateRequest().TenantID, relistCreateID)
	if err != nil || recorded.Status != operation.Unknown || recorded.Kind != operation.Create ||
		recorded.ProviderResourceUID != "" {
		return fmt.Errorf("fresh process replayed the pre-restart journal: %+v err=%v", recorded, err)
	}
	if prior.ReadSequence == 0 {
		return errors.New("recorded observation has no CCP read sequence")
	}
	read := relistRead(ctx, adapter)
	fence, attempts, err := provider.ConvergeRelist(provider.RelistAttemptLimit-5, pin.UID, prior.ReadSequence, read)
	if err != nil {
		return fmt.Errorf("relist did not converge: %w", err)
	}
	if fence.Phase != "NOT_READY" || fence.JobUID != pin.UID || fence.WorkloadUID == "" ||
		fence.WorkloadUID != prior.WorkloadUID || attempts < 1 || attempts > provider.RelistAttemptLimit {
		return fmt.Errorf("relist converged to the wrong state: %+v attempts=%d", fence, attempts)
	}
	var current provider.RelistProjection
	sequence := fence.ReadSequence
	for attempts < provider.RelistAttemptLimit {
		attempts++
		if sequence == ^uint64(0) {
			return errors.New("relist read sequence overflowed")
		}
		sequence++
		evidence, readErr := read()
		if readErr != nil {
			continue
		}
		projected, projErr := provider.ProjectRelistSnapshot(evidence)
		if projErr == nil {
			projected.ReadSequence = sequence
		}
		if projErr != nil || projected.JobUID != pin.UID {
			if projErr == nil && projected.JobUID != pin.UID {
				return errors.Join(provider.ErrInvalidKueueObservation, provider.ErrCrossKueueRelist)
			}
			continue
		}
		next, advErr := provider.AdvanceRelistFence(fence, projected)
		if errors.Is(advErr, provider.ErrStaleKueueRelist) || errors.Is(advErr, provider.ErrRelistInconclusive) {
			continue
		}
		if advErr != nil {
			return advErr
		}
		fence = next
		current = projected
		break
	}
	if current.JobUID != fence.JobUID || current.WorkloadUID != fence.WorkloadUID ||
		current.JobResourceVersion != fence.JobResourceVersion ||
		current.WorkloadResourceVersion != fence.WorkloadResourceVersion || current.Phase != "NOT_READY" {
		return fmt.Errorf("relist projection drifted from the fenced read: %+v fence=%+v", current, fence)
	}
	if current.JobResourceVersion == prior.JobResourceVersion && current.WorkloadResourceVersion == prior.WorkloadResourceVersion &&
		current.PodResourceVersion == prior.PodResourceVersion && current.PodUID == prior.PodUID {
		return errors.New("relist kept the stale pre-restart observation")
	}
	if prior.ReadSequence >= fence.ReadSequence {
		return errors.New("relist read sequence did not move past the recorded observation")
	}
	kept, staleErr := provider.AdvanceRelistFence(fence, prior)
	if !errors.Is(staleErr, provider.ErrStaleKueueRelist) || kept != fence {
		return fmt.Errorf("earlier read overwrote the relist fence: %+v err=%v", kept, staleErr)
	}
	duplicate, err := provider.AdvanceRelistFence(fence, current)
	if err != nil || duplicate != fence {
		return fmt.Errorf("current observation was not de-duplicated: %+v err=%v", duplicate, err)
	}
	successor := current
	successor.JobUID = "relist-successor-uid"
	successor.WorkloadUID = "relist-successor-workload"
	successor.JobResourceVersion = current.JobResourceVersion
	crossed, crossErr := provider.AdvanceRelistFence(fence, successor)
	if !errors.Is(crossErr, provider.ErrCrossKueueRelist) || crossed != fence || crossed.JobUID != pin.UID {
		return fmt.Errorf("same-name successor was projected onto the original: %+v err=%v", crossed, crossErr)
	}
	still, err := repo.GetOperation(ctx, relistCreateRequest().TenantID, relistCreateID)
	if err != nil || still.Status != operation.Unknown || still.ProviderResourceUID != "" {
		return fmt.Errorf("converge wrote the stale observation into the journal: %+v err=%v", still, err)
	}
	report := reportFromRelist("converge", current, attempts)
	report.Status = string(still.Status)
	report.PinDurable = true
	report.StaleRejected = true
	report.CrossRejected = true
	report.Deduped = true
	report.PriorWorkloadResourceVersion = prior.WorkloadResourceVersion
	report.PriorJobResourceVersion = prior.JobResourceVersion
	report.PriorReadSequence = prior.ReadSequence
	report.TargetUID = pin.UID
	if !relistInactive(report) || report.Projection != "NOT_READY" || report.KeptStale {
		return errors.New("converged relist observation was promoted")
	}
	return writeDurable(out, report)
}

// Recover the accepted CREATE only after the separate relist fence converges.
// A successful provider operation records the pinned Job, not GPU readiness.
func relistRecoverCreate(getenv func(string) string, out io.Writer) error {
	adapter, err := openQueuedBindingAdapter(getenv, admissionLocalQueue)
	if err != nil {
		return err
	}
	pins, store, err := openAdmissionPinStore(getenv)
	if err != nil {
		return err
	}
	defer func() { _ = pins.Close() }()
	pin, err := loadRelistPin(store)
	if err != nil {
		return err
	}
	journal, err := openRelistJournal(getenv)
	if err != nil {
		return err
	}
	defer func() { _ = journal.Close() }()
	repo, err := postgres.NewRepository(journal)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	request := pin.Request
	current, err := repo.GetOperation(ctx, request.TenantID, request.OperationID)
	if err != nil || current.Status != operation.Unknown || current.AllocationID != relistAllocation {
		return fmt.Errorf("expected accepted UNKNOWN CREATE: %v", err)
	}
	worker, err := relistWorker(repo, adapter)
	if err != nil {
		return err
	}
	next, err := worker.RecoverUnknown(ctx, request.TenantID, request.OperationID, "relist-create-recovery", time.Minute)
	if err != nil || next.Status != operation.Succeeded || next.ProviderResourceUID != pin.UID ||
		next.ProviderResourceID != pin.Namespace+"/"+pin.Name || next.AllocationID != relistAllocation {
		return fmt.Errorf("inspect-only accepted CREATE recovery failed: %+v err=%v", next, err)
	}
	details, err := repo.GetWorkloadDetails(ctx, request.TenantID, request.WorkloadID)
	if err != nil || len(details.Allocations) != 1 || len(details.Operations) != 1 ||
		details.Allocations[0].AllocationID != relistAllocation || details.Allocations[0].Phase != "PENDING" ||
		details.Operations[0].ID != next.ID || details.Operations[0].Status != operation.Succeeded ||
		details.Workload.ObservedPhase != "ACCEPTED" {
		return fmt.Errorf("unexpected accepted Workload projection after CREATE recovery: %v", err)
	}
	return writeDurable(out, relistReport{
		Phase: "recover-create", Status: string(next.Status), Result: string(operation.ResourcePresent),
		Projection: "NOT_READY", PinDurable: true, JobUID: pin.UID, JobName: pin.Name,
		OperationID: next.ID, AllocationID: next.AllocationID, AllocationPhase: details.Allocations[0].Phase,
	})
}

func relistJournalAcceptDelete(ctx context.Context, repo *postgres.Repository, store *provider.PostgresKueueJobBindingStore, remove provider.Request) (provider.KueueCreatePin, error) {
	pin, err := loadRelistPin(store)
	if err != nil {
		return provider.KueueCreatePin{}, err
	}
	if remove.TargetResourceUID != pin.UID || remove.TargetResourceID != smokeNamespace+"/"+pin.Name {
		return provider.KueueCreatePin{}, errors.New("delete request is not the pinned job")
	}
	target, err := repo.GetWorkloadDeleteTarget(ctx, remove.TenantID, remove.WorkloadID)
	if err != nil || target.Create.ID != pin.Request.OperationID ||
		target.Create.ProviderResourceID != remove.TargetResourceID || target.Create.ProviderResourceUID != remove.TargetResourceUID {
		return provider.KueueCreatePin{}, fmt.Errorf("delete target is not the accepted CREATE: %v", err)
	}
	pending, created, err := repo.AcceptWorkloadDelete(ctx, postgres.AcceptWorkloadDeleteParams{
		Scope: target.Scope,
		Operation: operation.Operation{
			ID: remove.OperationID, TenantID: remove.TenantID, WorkloadID: remove.WorkloadID,
			ProviderID: remove.ProviderID, IdempotencyKey: remove.IdempotencyKey,
			RequestDigest: remove.RequestDigest, Generation: remove.DesiredGeneration, Version: 1,
			Kind: operation.Delete, Status: operation.Pending,
			TargetResourceID: remove.TargetResourceID, TargetResourceUID: remove.TargetResourceUID,
		},
		CreateOperationID: pin.Request.OperationID,
		WorkloadEventID:   "workload-" + remove.OperationID,
		OperationEventID:  "operation-" + remove.OperationID,
		CorrelationID:     "kind-relist-delete",
	})
	if err != nil || !created {
		return provider.KueueCreatePin{}, fmt.Errorf("accept delete operation: created=%t err=%v", created, err)
	}
	if pending.Status != operation.Pending || pending.TargetResourceUID != pin.UID {
		return provider.KueueCreatePin{}, errors.New("DELETE acceptance did not persist the pinned target")
	}
	return pin, nil
}

func relistJournalDelete(ctx context.Context, repo *postgres.Repository, store *provider.PostgresKueueJobBindingStore, adapter *provider.KueueJobAdapter, remove provider.Request) (provider.KueueCreatePin, error) {
	pin, err := loadRelistPin(store)
	if err != nil {
		return provider.KueueCreatePin{}, err
	}
	pending, err := repo.GetAcceptedDeleteEvent(ctx, remove.TenantID, "operation-"+remove.OperationID)
	if err != nil || pending.Status != operation.Pending || pending.TargetResourceUID != pin.UID ||
		pending.TargetResourceID != remove.TargetResourceID {
		return provider.KueueCreatePin{}, fmt.Errorf("missing pinned accepted DELETE: %v", err)
	}
	dispatcher, err := recovery.NewDeleteDispatcher(repo, map[string]recovery.RegisteredProvider{
		relistProvider: {
			Adapter: adapter, ClusterScope: smokeNamespace, Source: relistSource,
			AdapterVersion: relistVersion, CapabilityDigest: relistCapability,
		},
	})
	if err != nil {
		return provider.KueueCreatePin{}, err
	}
	unknown, err := dispatcher.ReconcileEvent(ctx, pending.TenantID, "operation-"+pending.ID, "relist-delete-writer", time.Minute)
	if err != nil {
		return provider.KueueCreatePin{}, fmt.Errorf("uid-fenced accepted DELETE dispatch: %w", err)
	}
	if unknown.Status != operation.Unknown || unknown.ProviderResourceUID != "" || unknown.TargetResourceUID != pin.UID {
		return provider.KueueCreatePin{}, fmt.Errorf("delete journal was not UNKNOWN: %+v", unknown)
	}

	tomb, ok, err := store.GetDeleteTombstone(smokeNamespace, remove)
	if err != nil || !ok || !tomb.Acknowledged || tomb.UID != pin.UID || tomb.Name != pin.Name {
		return provider.KueueCreatePin{}, fmt.Errorf("delete tombstone not acknowledged: %+v present=%t err=%v", tomb, ok, err)
	}
	return pin, nil
}

func relistAcceptDelete(getenv func(string) string, out io.Writer) error {
	journal, err := openRelistJournal(getenv)
	if err != nil {
		return err
	}
	defer func() { _ = journal.Close() }()
	repo, err := postgres.NewRepository(journal)
	if err != nil {
		return err
	}
	pins, store, err := openAdmissionPinStore(getenv)
	if err != nil {
		return err
	}
	defer func() { _ = pins.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := ensureRelistProvider(ctx, repo); err != nil {
		return err
	}
	create, err := repo.GetOperation(ctx, relistCreateRequest().TenantID, relistCreateID)
	if err != nil || create.Status != operation.Succeeded || create.AllocationID != relistAllocation {
		return fmt.Errorf("missing reconciled accepted CREATE: %v", err)
	}
	pin, err := loadRelistPin(store)
	if err != nil {
		return err
	}
	if create.ProviderResourceUID != pin.UID || create.ProviderResourceID != pin.Namespace+"/"+pin.Name {
		return errors.New("reconciled CREATE does not match pinned Job")
	}
	if _, err := relistJournalAcceptDelete(ctx, repo, store, relistDeleteRequest(smokeNamespace+"/"+pin.Name, pin.UID)); err != nil {
		return err
	}
	return writeDurable(out, relistReport{
		Phase: "accept-delete", Status: string(operation.Pending), Projection: "NOT_READY",
		JobUID: pin.UID, JobName: pin.Name, TargetUID: pin.UID, OperationID: relistDeleteID, PinDurable: true,
	})
}

func relistDelete(getenv func(string) string, out io.Writer) error {
	journal, err := openRelistDeleteWorker(getenv)
	if err != nil {
		return err
	}
	defer func() { _ = journal.Close() }()
	repo, err := postgres.NewRepository(journal)
	if err != nil {
		return err
	}
	pins, store, err := openAdmissionPinStore(getenv)
	if err != nil {
		return err
	}
	defer func() { _ = pins.Close() }()
	adapter, err := openQueuedBindingAdapter(getenv, admissionLocalQueue)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pin, err := loadRelistPin(store)
	if err != nil {
		return err
	}
	if _, err := relistJournalDelete(ctx, repo, store, adapter, relistDeleteRequest(smokeNamespace+"/"+pin.Name, pin.UID)); err != nil {
		return err
	}
	if err := writeDurable(out, relistReport{
		Phase: "delete", Status: string(operation.Unknown), Projection: "NOT_READY",
		TombstoneDurable: true, Acknowledged: true, JobUID: pin.UID, JobName: pin.Name,
		TargetUID: pin.UID, OperationID: relistDeleteID, PinDurable: true,
	}); err != nil {
		return err
	}
	holdUntilKilled()
	return errors.New("relist delete process unexpectedly survived SIGKILL")
}

func relistRecoverDelete(getenv func(string) string, out io.Writer) error {
	journal, err := openRelistDeleteWorker(getenv)
	if err != nil {
		return err
	}
	defer func() { _ = journal.Close() }()
	repo, err := postgres.NewRepository(journal)
	if err != nil {
		return err
	}
	pins, store, err := openAdmissionPinStore(getenv)
	if err != nil {
		return err
	}
	defer func() { _ = pins.Close() }()
	adapter, err := openQueuedBindingAdapter(getenv, admissionLocalQueue)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pin, err := loadRelistPin(store)
	if err != nil {
		return err
	}
	remove := relistDeleteRequest(smokeNamespace+"/"+pin.Name, pin.UID)
	previous, err := repo.GetOperation(ctx, remove.TenantID, remove.OperationID)
	if err != nil || previous.Status != operation.Unknown || previous.Kind != operation.Delete ||
		previous.TargetResourceUID != pin.UID || previous.ProviderResourceUID != "" {
		return fmt.Errorf("delete journal is not UNKNOWN: %+v err=%v", previous, err)
	}
	dispatcher, err := recovery.NewDeleteDispatcher(repo, map[string]recovery.RegisteredProvider{
		relistProvider: {
			Adapter: journalReadOnly{Adapter: adapter}, ClusterScope: smokeNamespace, Source: relistSource,
			AdapterVersion: relistVersion, CapabilityDigest: relistCapability,
		},
	})
	if err != nil {
		return err
	}
	// A fresh process has no broker delivery to replay. Recover the committed
	// acceptance by scanning the journal; the adapter cannot Apply.
	sweepCtx, stopSweep := context.WithCancel(ctx)
	defer stopSweep()
	var next operation.Operation
	var sweepErr error
	err = dispatcher.RunSweep(sweepCtx, recovery.DeleteSweepConfig{
		TenantID: remove.TenantID, Owner: "relist-delete-recovery",
		LeaseTTL: time.Minute, PageTimeout: 30 * time.Second,
		Interval: time.Second, PageSize: 100,
	}, func(results []recovery.DeleteWakeupResult, err error) {
		defer stopSweep()
		if err != nil {
			sweepErr = err
			return
		}
		if len(results) != 1 || results[0].EventID != "operation-"+remove.OperationID {
			sweepErr = errors.New("disposable DELETE recovery did not find the expected committed event")
			return
		}
		next, sweepErr = results[0].Operation, results[0].Err
	})
	if sweepErr != nil {
		return fmt.Errorf("inspect-only delete sweep: %w", sweepErr)
	}
	if !errors.Is(err, context.Canceled) || next.ID != remove.OperationID {
		return fmt.Errorf("delete sweep did not stop after recovering its operation: %v", err)
	}
	tomb, ok, err := store.GetDeleteTombstone(smokeNamespace, remove)
	if err != nil || !ok || !tomb.Acknowledged || tomb.UID != pin.UID {
		return fmt.Errorf("tombstone drifted: %+v present=%t err=%v", tomb, ok, err)
	}
	if next.Status != operation.Succeeded || next.ProviderResourceUID != "" || next.TargetResourceUID != pin.UID ||
		next.FenceToken <= previous.FenceToken {
		return fmt.Errorf("delete recovery was not TARGET_ABSENT: %+v", next)
	}
	obs, err := adapter.Inspect(ctx, remove)
	if err != nil || obs.Result != operation.TargetAbsent || obs.TargetResourceUID != pin.UID || obs.ResourceUID != "" {
		return fmt.Errorf("fresh inspect was not TARGET_ABSENT: %+v err=%v", obs, err)
	}
	var allocationID, allocationPhase string
	err = journal.QueryRowContext(ctx, `SELECT a.allocation_id,a.phase
		FROM public.compute_workloads w JOIN public.compute_allocations a
		ON a.tenant_id=w.tenant_id AND a.workload_id=w.workload_id AND a.allocation_id=w.latest_allocation_id
		WHERE w.tenant_id=$1 AND w.workload_id=$2 AND w.desired_generation=$3
		AND w.desired_state='DELETE_REQUESTED' AND w.observed_phase='RELEASING'
		AND a.desired_generation=$4 AND a.phase='RELEASING'`,
		remove.TenantID, remove.WorkloadID, remove.DesiredGeneration, pin.Request.DesiredGeneration).Scan(&allocationID, &allocationPhase)
	if err != nil || allocationID != relistAllocation {
		return fmt.Errorf("unexpected scoped delete recovery projection: %v", err)
	}
	return writeDurable(out, relistReport{
		Phase: "recover-delete", Status: string(next.Status), Projection: "NOT_READY",
		Result: string(obs.Result), TargetUID: pin.UID, JobName: pin.Name,
		AbsenceObserved: true, SweepRecovered: true, TombstoneDurable: true, Acknowledged: true,
		OperationID: relistDeleteID, PinDurable: true,
		AllocationID: allocationID, AllocationPhase: allocationPhase,
	})
}

func relistSuccessorHold(getenv func(string) string, out io.Writer) error {
	journal, err := openRelistJournal(getenv)
	if err != nil {
		return err
	}
	defer func() { _ = journal.Close() }()
	repo, err := postgres.NewRepository(journal)
	if err != nil {
		return err
	}
	pins, store, err := openAdmissionPinStore(getenv)
	if err != nil {
		return err
	}
	defer func() { _ = pins.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if err := ensureRelistProvider(ctx, repo); err != nil {
		return err
	}
	pin, err := loadRelistPin(store)
	if err != nil {
		return err
	}
	original, err := repo.GetOperation(ctx, "tenant-a", relistDeleteID)
	if err != nil || original.Kind != operation.Delete || original.TargetResourceUID != pin.UID {
		return fmt.Errorf("original delete target is not journaled: %+v err=%v", original, err)
	}
	remove := relistSuccessorRequest(smokeNamespace+"/"+pin.Name, pin.UID)
	pending, created, err := repo.CreateOperation(ctx, operation.Operation{
		ID: remove.OperationID, TenantID: remove.TenantID, WorkloadID: remove.WorkloadID,
		ProviderID: remove.ProviderID, IdempotencyKey: remove.IdempotencyKey,
		RequestDigest: remove.RequestDigest, Generation: remove.DesiredGeneration, Version: 1,
		Kind: operation.Delete, Status: operation.Pending,
		TargetResourceID: remove.TargetResourceID, TargetResourceUID: remove.TargetResourceUID,
	}, "operation-"+remove.OperationID, "kind-relist-successor")
	if err != nil || !created {
		return fmt.Errorf("record successor delete: created=%t err=%v", created, err)
	}
	claimed, err := repo.ClaimOperation(ctx, remove.TenantID, remove.OperationID, pending.Version, "relist-successor-writer", time.Minute)
	if err != nil {
		return err
	}
	started, err := repo.StartOperation(ctx, remove.TenantID, remove.OperationID, claimed.Version, "relist-successor-writer", claimed.FenceToken)
	if err != nil {
		return err
	}
	unknown, err := repo.MarkOperationUnknown(ctx, remove.TenantID, remove.OperationID, started.Version, "relist-successor-writer", started.FenceToken)
	if err != nil || unknown.Status != operation.Unknown || unknown.TargetResourceUID != pin.UID || unknown.ProviderResourceUID != "" {
		return fmt.Errorf("successor journal was not UNKNOWN: %+v err=%v", unknown, err)
	}
	if err := writeDurable(out, relistReport{
		Phase: "successor", Status: string(unknown.Status), Projection: "NOT_READY",
		JobUID: pin.UID, JobName: pin.Name, TargetUID: pin.UID, OperationID: relistSuccessor,
	}); err != nil {
		return err
	}
	holdUntilKilled()
	return errors.New("relist successor process unexpectedly survived SIGKILL")
}

func relistRecoverSuccessor(getenv func(string) string, out io.Writer) error {
	journal, err := openRelistJournal(getenv)
	if err != nil {
		return err
	}
	defer func() { _ = journal.Close() }()
	repo, err := postgres.NewRepository(journal)
	if err != nil {
		return err
	}
	pins, store, err := openAdmissionPinStore(getenv)
	if err != nil {
		return err
	}
	defer func() { _ = pins.Close() }()
	adapter, err := openQueuedBindingAdapter(getenv, admissionLocalQueue)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pin, err := loadRelistPin(store)
	if err != nil {
		return err
	}
	remove := relistSuccessorRequest(smokeNamespace+"/"+pin.Name, pin.UID)
	previous, err := repo.GetOperation(ctx, remove.TenantID, remove.OperationID)
	if err != nil || previous.Status != operation.Unknown || previous.TargetResourceUID != pin.UID {
		return fmt.Errorf("successor journal is not UNKNOWN: %+v err=%v", previous, err)
	}
	worker, err := relistWorker(repo, adapter)
	if err != nil {
		return err
	}
	next, err := worker.RecoverUnknown(ctx, remove.TenantID, remove.OperationID, "relist-successor-recovery", time.Minute)
	if err != nil {
		return err
	}
	if next.Status != operation.ManualReview || next.ManualReviewCode != "JOB_UID_REPLACED" ||
		next.ProviderResourceUID != "" || next.TargetResourceUID != pin.UID || next.FenceToken <= previous.FenceToken {
		return fmt.Errorf("successor recovery did not leave JOB_UID_REPLACED: %+v", next)
	}
	obs, err := adapter.Inspect(ctx, relistCreateRequest())
	if err != nil || obs.Result != operation.ObservationConflict || obs.ReasonCode != "JOB_UID_REPLACED" || obs.ResourceUID != "" {
		return fmt.Errorf("create inspect adopted the successor: %+v err=%v", obs, err)
	}
	return writeDurable(out, relistReport{
		Phase: "recover-successor", Status: string(next.Status), Projection: "NOT_READY",
		Result: string(obs.Result), ReasonCode: obs.ReasonCode, JobName: pin.Name,
		TargetUID: pin.UID, OperationID: relistSuccessor,
	})
}

func runRelist(args []string, getenv func(string) string, out io.Writer) error {
	phase, err := parseRelistArgs(args)
	if err != nil {
		return err
	}
	switch phase {
	case "record":
		return relistRecord(getenv, out)
	case "window":
		return relistWindow(getenv, out)
	case "converge":
		return relistConverge(getenv, out)
	case "recover-create":
		return relistRecoverCreate(getenv, out)
	case "accept-delete":
		return relistAcceptDelete(getenv, out)
	case "delete":
		return relistDelete(getenv, out)
	case "recover-delete":
		return relistRecoverDelete(getenv, out)
	case "successor":
		return relistSuccessorHold(getenv, out)
	case "recover-successor":
		return relistRecoverSuccessor(getenv, out)
	default:
		return errors.New("unknown relist phase")
	}
}

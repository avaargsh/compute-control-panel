package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// The runner starts this test in a different process from canonical staging,
// with a separate name-scoped ServiceAccount. It reads the original CREATE
// pin from PostgreSQL; no in-memory binding or caller-supplied UID adoption.
// Fixture-only source revocation authorizes the canonical cleanup Operation.
// The real worker is killed before reconciliation; no GPU release is inferred.
func TestPDPostgresKubeJobSetCleanup(t *testing.T) {
	if os.Getenv("CCP_PD_KIND_CLEANUP_MODE") == "" {
		t.Skip("requires disposable Kind cleanup harness")
	}
	const ns = "ccp-pd-paired-smoke"
	mode := os.Getenv("CCP_PD_KIND_CLEANUP_MODE")
	if os.Getenv("CCP_DISPOSABLE_KIND_SMOKE") != "1" ||
		os.Getenv("CCP_PD_KIND_NAMESPACE") != ns ||
		(mode != "delete" && mode != "replay") {
		t.Fatal("requires explicit disposable cleanup fixture")
	}
	for _, key := range []string{
		"DATABASE_URL", "CCP_PD_KIND_BINDING_DSN", "CCP_PD_KIND_API_URL",
		"CCP_PD_KIND_CA_PATH", "CCP_PD_KIND_CLEANUP_TOKEN_PATH",
		"CCP_PD_KIND_RECEIPT_PATH", "CCP_PD_KIND_CLEANUP_RECEIPT_PATH",
		"CCP_PD_KIND_JOBSET_NAME", "CCP_PD_KIND_CLEANUP_BINARY",
	} {
		if os.Getenv(key) == "" {
			t.Fatalf("missing cleanup fixture field %s", key)
		}
	}
	db := openIntegrationDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if string(pdFaultKubectl(t, ctx, nil, "config", "current-context")) != "kind-ccp-kueue-smoke\n" {
		t.Fatal("not disposable Kind context")
	}
	var staged struct {
		IntentID string `json:"intent_id"`
		UID      string `json:"uid"`
	}
	raw, err := os.ReadFile(os.Getenv("CCP_PD_KIND_RECEIPT_PATH"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &staged); err != nil || len(staged.IntentID) != 64 || staged.UID == "" {
		t.Fatal("missing canonical staging receipt")
	}
	name := os.Getenv("CCP_PD_KIND_JOBSET_NAME")
	plan := provider.PDJobSetPlan{
		IntentID: staged.IntentID, PrefillReplicas: 1, DecodeReplicas: 1,
		PrefillGPUsPerReplica: 1, DecodeGPUsPerReplica: 1,
		ResourceClaimTemplateName: "pd-gpu",
	}
	var pinnedUID string
	if err := db.QueryRowContext(ctx, `SELECT tenant_id,workload_id,provider_id,desired_generation,job_uid
		FROM public.kueue_job_create_pins
		WHERE namespace=$1 AND operation_id=$2 AND job_name=$3 AND operation_kind='CREATE'
		  AND request_digest=$4`, ns, "pd-operation-"+staged.IntentID, name, "sha256:"+staged.IntentID).
		Scan(&plan.TenantID, &plan.WorkloadID, &plan.ProviderID, &plan.Generation, &pinnedUID); err != nil || pinnedUID != staged.UID {
		t.Fatalf("original CREATE pin not recovered: %v", err)
	}
	req := provider.Request{
		OperationID: pdCleanupID(plan.IntentID),
		TenantID:    plan.TenantID, WorkloadID: plan.WorkloadID, ProviderID: plan.ProviderID,
		IdempotencyKey: "pd-delete-" + plan.IntentID, RequestDigest: "sha256:" + plan.IntentID,
		DesiredGeneration: plan.Generation, Kind: operation.Delete,
		TargetResourceID: ns + "/" + name, TargetResourceUID: pinnedUID,
	}
	writer, err := provider.NewServiceAccountPDJobSetDeleteAdapter(
		os.Getenv("CCP_PD_KIND_API_URL"), os.Getenv("CCP_PD_KIND_CA_PATH"),
		os.Getenv("CCP_PD_KIND_CLEANUP_TOKEN_PATH"), ns, ns,
		os.Getenv("CCP_PD_KIND_BINDING_DSN"), plan,
	)
	if err != nil {
		t.Fatalf("dedicated cleanup adapter: %v", err)
	}
	defer writer.Close()
	repo, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	owner := PDIntentOwner{TenantID: plan.TenantID}
	var poolID string
	if err := db.QueryRowContext(ctx, `SELECT i.project_id,i.owner_service,i.owner_resource_type,i.owner_resource_id,p.pool_id
		FROM public.compute_pd_intents i JOIN public.compute_pd_promotions p ON p.intent_id=i.intent_id
		WHERE i.intent_id=$1 AND i.tenant_id=$2`, plan.IntentID, plan.TenantID).
		Scan(&owner.ProjectID, &owner.Service, &owner.ResourceType, &owner.ResourceID, &poolID); err != nil {
		t.Fatal(err)
	}
	var cleanup operation.Operation
	var result operation.Observation
	if mode == "delete" {
		// Inspect may not claim absence (or success) before a DELETE intent.
		before, err := writer.Inspect(ctx, req)
		if err != nil || before.Result != operation.ObservationConflict ||
			before.ReasonCode != "PD_JOBSET_DELETE_NOT_RECORDED" {
			t.Fatalf("unrecorded cleanup unexpectedly proved deletion: %+v %v", before, err)
		}
		wrong := req
		wrong.TargetResourceUID = "not-the-original-uid"
		if _, err := writer.Apply(ctx, wrong); !errors.Is(err, provider.ErrOperationConflict) {
			t.Fatalf("unbound DELETE was not denied: %v", err)
		}
		var count int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.kueue_job_delete_tombstones
			WHERE namespace=$1 AND tenant_id=$2 AND operation_id=$3`,
			ns, req.TenantID, req.OperationID).Scan(&count); err != nil || count != 0 {
			t.Fatalf("wrong UID wrote DELETE intent: count=%d err=%v", count, err)
		}
		// Cleanup requires an explicit independent revocation, not mere expiry
		// or a request from a mismatched owner.
		if _, _, err := repo.AcceptPDCleanupOperation(ctx, owner, plan.IntentID, "cleanup-kind"); !errors.Is(err, ErrPDCleanupBlocked) {
			t.Fatalf("unrevoked source accepted cleanup: %v", err)
		}
		setRevoked := func(revoked bool) {
			t.Helper()
			if _, err := db.ExecContext(ctx, `UPDATE public.compute_pd_intent_fences SET revoked=$2,fence_version=fence_version+1
				WHERE tenant_id=$1 AND workload_id=$3`, plan.TenantID, revoked, plan.WorkloadID); err != nil {
				t.Fatal(err)
			}
		}
		setRevoked(true)
		wrongOwner := owner
		wrongOwner.ResourceID += "wrong"
		if _, _, err := repo.AcceptPDCleanupOperation(ctx, wrongOwner, plan.IntentID, "cleanup-kind"); !errors.Is(err, ErrPDCleanupBlocked) {
			t.Fatalf("wrong owner accepted cleanup: %v", err)
		}
		accepted, created, err := repo.AcceptPDCleanupOperation(ctx, owner, plan.IntentID, "cleanup-kind")
		if err != nil || !created || accepted.Operation.ID != req.OperationID ||
			accepted.Operation.TargetResourceUID != req.TargetResourceUID || accepted.Operation.TargetResourceID != req.TargetResourceID ||
			accepted.Operation.Status != operation.Pending {
			t.Fatalf("canonical cleanup acceptance: %+v %t %v", accepted, created, err)
		}
		again, created, err := repo.AcceptPDCleanupOperation(ctx, owner, plan.IntentID, "cleanup-kind-replay")
		if err != nil || created || again != accepted {
			t.Fatalf("cleanup acceptance replay: %+v %t %v", again, created, err)
		}
		if _, err := repo.ClaimOperation(ctx, owner.TenantID, req.OperationID, 1, "generic-worker", time.Minute); !errors.Is(err, operation.ErrTransition) {
			t.Fatalf("generic worker acquired PD cleanup: %v", err)
		}
		journalDSN := provisionPDCleanupKindRole(t, ctx, db, owner, poolID, accepted.Operation, plan.IntentID)
		const worker = "pd-cleanup-kind-worker"
		eventID := pdCleanupEventID(plan.IntentID)
		// Publish the wake-up before dispatch: a lost broker consumer must
		// not strand the reserved operation.
		if _, err := db.ExecContext(ctx, `UPDATE public.compute_outbox_events SET delivery_state='PUBLISHED',published_at=clock_timestamp()
			WHERE event_id=$1`, eventID); err != nil {
			t.Fatal(err)
		}
		// Use the installed command, not a test binary or fixture stdin.
		// Negative bootstrap must exit without offering the accepted operation.
		badOwner := owner
		badOwner.ResourceID += "-unmapped"
		rejected := startCleanupCommand(t, ctx, badOwner, worker, plan.ProviderID, poolID, journalDSN)
		if err := rejected.wait(); err == nil || !rejected.hasLog("pd_cleanup_worker_failed", "", "") ||
			rejected.hasLog("pd_cleanup_worker_started", "", "") ||
			!rejected.hasFailureReason("restricted cleanup journal startup failed") {
			t.Fatal("installed cleanup accepted a mismatched database scope")
		}
		if pending, err := repo.GetOperation(ctx, owner.TenantID, req.OperationID); err != nil || pending.Status != operation.Pending {
			t.Fatalf("failed bootstrap changed cleanup operation: %+v %v", pending, err)
		}
		cmd := startCleanupCommand(t, ctx, owner, worker, plan.ProviderID, poolID, journalDSN)
		cmd.awaitLog(t, ctx, "pd_cleanup_event", eventID, string(operation.InFlight))
		if err := cmd.command.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		var exited *exec.ExitError
		if err := cmd.wait(); !errors.As(err, &exited) {
			t.Fatalf("expected killed cleanup command: %v", err)
		}
		status, ok := exited.Sys().(syscall.WaitStatus)
		if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
			t.Fatal("cleanup process did not receive SIGKILL")
		}
		started, err := repo.GetOperation(ctx, owner.TenantID, req.OperationID)
		if err != nil || started.Status != operation.InFlight || started.LeaseOwner != worker || started.FenceToken == 0 {
			t.Fatalf("dispatch did not persist IN_FLIGHT: %+v %v", started, err)
		}
		if ids, err := repo.ListAcceptedPDCleanupWakeups(ctx, owner, plan.ProviderID, poolID, req.TargetResourceID, "", 10); err != nil || len(ids) != 0 {
			t.Fatalf("live lease was offered to another worker: %v %v", ids, err)
		}
		// Source permission is restored after effect, before recovery. The
		// same current write fence must deny Apply, but history must resolve.
		setRevoked(false)
		calls := 0
		probe := func(context.Context, PDCleanupLease) error { calls++; return nil }
		if _, err := repo.WithCurrentPDCleanupFence(ctx, owner, plan.IntentID, started.Version, worker, started.FenceToken, probe); !errors.Is(err, ErrPDCleanupBlocked) || calls != 0 {
			t.Fatalf("restored source crossed effect fence: %v calls=%d", err, calls)
		}
		history, err := repo.GetAcceptedPDCleanupEvent(ctx, owner, eventID)
		if err != nil || history.Operation != started {
			t.Fatalf("historical acceptance lost after restoring source: %+v %v", history, err)
		}
		for {
			ids, err := repo.ListAcceptedPDCleanupWakeups(ctx, owner, plan.ProviderID, poolID, req.TargetResourceID, "", 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(ids) == 1 && ids[0] == eventID {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("expired cleanup lease not discovered")
			case <-time.After(100 * time.Millisecond):
			}
		}
		// The restart is a fresh OS process, with a fresh restricted
		// adapter and no manually expired lease or fabricated observation.
		restart := startCleanupCommand(t, ctx, owner, "pd-cleanup-inspector", plan.ProviderID, poolID, journalDSN)
		restart.awaitLog(t, ctx, "pd_cleanup_event", eventID, string(operation.Succeeded))
		if err := restart.command.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if err := restart.wait(); err != nil || !restart.hasLog("pd_cleanup_worker_stopped", "", "") {
			t.Fatalf("installed cleanup worker did not shut down cleanly: %v", err)
		}
		t.Log("pd_cleanup_installed_worker=PASS config_file=true file_credentials=true scope_rejected=true sigkill=true sigterm=true")
		cleanup, err = repo.GetOperation(ctx, owner.TenantID, req.OperationID)
		if err != nil || cleanup.Status != operation.Succeeded || cleanup.FenceToken < started.FenceToken+2 {
			t.Fatalf("cleanup failed independent reconciliation: %+v %v", cleanup, err)
		}
		var details []byte
		if err := db.QueryRowContext(ctx, `SELECT details FROM public.compute_resource_observations
			WHERE tenant_id=$1 AND compute_operation_id=$2 AND operation_result='TARGET_ABSENT'`,
			owner.TenantID, req.OperationID).Scan(&details); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(details, &result); err != nil || result.Result != operation.TargetAbsent ||
			result.TargetResourceUID != pinnedUID || result.ResourceVersion != "kubernetes-jobset/absent" {
			t.Fatalf("DELETE absence not scoped to original UID: %+v %v", result, err)
		}
		if ids, err := repo.ListAcceptedPDCleanupWakeups(ctx, owner, plan.ProviderID, poolID, req.TargetResourceID, "", 10); err != nil || len(ids) != 0 {
			t.Fatalf("terminal cleanup still discoverable: %v %v", ids, err)
		}
		setRevoked(true)
	} else {
		cleanup, err = repo.GetOperation(ctx, owner.TenantID, req.OperationID)
		if err != nil || cleanup.Status != operation.Succeeded {
			t.Fatalf("missing canonical cleanup history: %+v %v", cleanup, err)
		}
		if _, err := repo.ClaimPDCleanupOperation(ctx, owner, plan.IntentID, cleanup.Version, "replay-worker", time.Minute); !errors.Is(err, operation.ErrTransition) {
			t.Fatalf("terminal cleanup entered another lease: %v", err)
		}
		// Runner has created a same-name successor with a new UID after
		// foreground GC. A fresh process must neither adopt nor delete it.
		result, err = writer.Inspect(ctx, req)
		if err != nil || result.Result != operation.ObservationConflict || result.ReasonCode != "PD_JOBSET_UID_REPLACED" {
			t.Fatalf("same-name successor not detected: %+v %v", result, err)
		}
		if _, err := writer.Apply(ctx, req); !errors.Is(err, provider.ErrOperationConflict) {
			t.Fatalf("DELETE replay accepted successor: %v", err)
		}
	}
	var acknowledged bool
	var tombstoneUID string
	if err := db.QueryRowContext(ctx, `SELECT job_uid,acknowledged FROM public.kueue_job_delete_tombstones
		WHERE namespace=$1 AND tenant_id=$2 AND operation_id=$3 AND job_name=$4
		  AND target_resource_uid=$5 AND target_resource_id=$6 AND request_digest=$7`,
		ns, req.TenantID, req.OperationID, name, pinnedUID, req.TargetResourceID, req.RequestDigest).
		Scan(&tombstoneUID, &acknowledged); err != nil || !acknowledged || tombstoneUID != pinnedUID {
		t.Fatalf("missing original UID tombstone: %v", err)
	}
	var allocationPhase, operationStatus, createUID string
	if err := db.QueryRowContext(ctx, `SELECT a.phase,o.status,o.provider_resource_uid
		FROM public.compute_allocations a JOIN public.compute_operations o ON o.allocation_id=a.allocation_id
		WHERE a.tenant_id=$1 AND a.workload_id=$2 AND a.desired_generation=$3
		  AND o.compute_operation_id=$4`, plan.TenantID, plan.WorkloadID, plan.Generation,
		"pd-operation-"+plan.IntentID).Scan(&allocationPhase, &operationStatus, &createUID); err != nil ||
		allocationPhase != "PENDING" || operationStatus != "SUCCEEDED" || createUID != pinnedUID {
		t.Fatalf("cleanup changed canonical allocation or CREATE history: phase=%s status=%s err=%v", allocationPhase, operationStatus, err)
	}
	receipt, err := json.Marshal(map[string]any{
		"mode": mode, "uid": pinnedUID, "result": result.Result,
		"reason": result.ReasonCode, "durable_tombstone": acknowledged,
		"allocation_phase": allocationPhase, "physical_gpu_verified": false,
		"cleanup_operation_status": cleanup.Status, "canonical_cleanup": true, "cleanup_sigkill": mode == "delete", "worker_sweep": mode == "delete", "historical_recovery": mode == "delete", "restricted_journal": mode == "delete", "installed_worker": mode == "delete", "graceful_shutdown": mode == "delete",
		"released": false, "driver_unprepared": false, "cost_final": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("CCP_PD_KIND_CLEANUP_RECEIPT_PATH"), receipt, 0600); err != nil {
		t.Fatal(err)
	}
	t.Logf("PD inert cleanup %s: %s; original UID=%s Allocation=%s", mode, result.Result, pinnedUID, allocationPhase)
}

// The real executable receives only a trusted configuration path and mounted
// credential files. No parent environment, fixture admin DSN, or stdin.
type cleanupCommand struct {
	command *exec.Cmd
	logPath string
	done    chan error
	waited  bool
}

func startCleanupCommand(t *testing.T, ctx context.Context, owner PDIntentOwner, worker, providerID, poolID, journalDSN string) *cleanupCommand {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal("cannot write private worker fixture")
		}
		return path
	}
	ns := os.Getenv("CCP_PD_KIND_NAMESPACE")
	raw, err := json.Marshal(map[string]string{
		"tenant_id": owner.TenantID, "project_id": owner.ProjectID,
		"owner_service": owner.Service, "owner_resource_type": owner.ResourceType, "owner_resource_id": owner.ResourceID,
		"worker_id": worker, "provider_id": providerID, "pool_id": poolID,
		"namespace": ns, "jobset_name": os.Getenv("CCP_PD_KIND_JOBSET_NAME"), "local_queue": ns,
		"resource_claim_template_name": "pd-gpu", "api_url": os.Getenv("CCP_PD_KIND_API_URL"),
		"ca_file": os.Getenv("CCP_PD_KIND_CA_PATH"), "token_file": os.Getenv("CCP_PD_KIND_CLEANUP_TOKEN_PATH"),
		"journal_dsn_file": write("journal.dsn", []byte(journalDSN)),
		"binding_dsn_file": write("binding.dsn", []byte(os.Getenv("CCP_PD_KIND_BINDING_DSN"))),
		"lease_ttl":        "10s", "sweep_interval": "200ms",
	})
	if err != nil {
		t.Fatal(err)
	}
	path := write("worker.json", raw)
	logPath := filepath.Join(dir, "worker.log")
	output, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, os.Getenv("CCP_PD_KIND_CLEANUP_BINARY"), "--config", path)
	cmd.Env = []string{}
	cmd.Stdout, cmd.Stderr = output, output
	err = cmd.Start()
	_ = output.Close()
	if err != nil {
		t.Fatal(err)
	}
	p := &cleanupCommand{command: cmd, logPath: logPath, done: make(chan error, 1)}
	go func() { p.done <- cmd.Wait() }()
	t.Cleanup(func() {
		if !p.waited {
			_ = cmd.Process.Kill()
			_ = p.wait()
		}
	})
	return p
}

func (p *cleanupCommand) wait() error {
	p.waited = true
	return <-p.done
}

func (p *cleanupCommand) hasLog(message, eventID, status string) bool {
	raw, err := os.ReadFile(p.logPath)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		var record struct {
			Message string `json:"msg"`
			EventID string `json:"event_id"`
			Status  string `json:"status"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Message == message &&
			record.EventID == eventID && record.Status == status {
			return true
		}
	}
	return false
}

func (p *cleanupCommand) hasFailureReason(reason string) bool {
	raw, err := os.ReadFile(p.logPath)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		var record struct {
			Message string `json:"msg"`
			Reason  string `json:"reason"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Message == "pd_cleanup_worker_failed" && record.Reason == reason {
			return true
		}
	}
	return false
}

func (p *cleanupCommand) awaitLog(t *testing.T, ctx context.Context, message, eventID, status string) {
	t.Helper()
	for {
		if p.hasLog(message, eventID, status) {
			return
		}
		select {
		case err := <-p.done:
			p.waited = true
			t.Fatalf("installed worker exited before %s/%s: %v", message, status, err)
		case <-ctx.Done():
			t.Fatalf("installed worker did not report %s/%s: %v", message, status, ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
}

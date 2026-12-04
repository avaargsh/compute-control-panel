package pdstaging

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// TestDisposablePDStageProcess is an opt-in child of the real kind/PG golden
// test. It is never compiled into a production executable or mounted as a route.
func TestDisposablePDStageProcess(t *testing.T) {
	if os.Getenv("CCP_PD_KIND_STAGE_CHILD") != "1" {
		t.Skip("requires disposable golden test parent")
	}
	if os.Getenv("CCP_DISPOSABLE_KIND_SMOKE") != "1" ||
		os.Getenv("CCP_PD_KIND_NAMESPACE") != "ccp-pd-paired-smoke" {
		t.Fatal("requires explicit disposable kind fixture")
	}
	var input struct {
		Owner                        postgres.PDIntentOwner
		IntentID, Worker, ProviderID string
		PoolID, Marker               string
		Version, Token               uint64
	}
	decoder := json.NewDecoder(os.Stdin)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal("could not open fixture database")
	}
	defer db.Close()
	repo, err := postgres.NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	namespace := os.Getenv("CCP_PD_KIND_NAMESPACE")
	cfg := Config{
		APIURL: os.Getenv("CCP_PD_KIND_API_URL"), CAPath: os.Getenv("CCP_PD_KIND_CA_PATH"),
		TokenPath: os.Getenv("CCP_PD_KIND_TOKEN_PATH"), BindingDSN: os.Getenv("CCP_PD_KIND_BINDING_DSN"),
		Namespace: namespace, LocalQueue: namespace, ResourceClaimTemplateName: "pd-gpu",
		TenantID: input.Owner.TenantID, ProjectID: input.Owner.ProjectID,
		ProviderID: input.ProviderID, PoolID: input.PoolID,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stage, err := StageInertPDJobSet(ctx, repo, input.Owner, input.IntentID, input.Version, input.Worker, input.Token, cfg)
	if err != nil {
		t.Fatalf("canonical stage failed: %v", err)
	}
	if stage.Operation.Status != operation.InFlight || stage.Operation.ID != "pd-operation-"+input.IntentID ||
		stage.Operation.Version != input.Version || stage.Operation.FenceToken != input.Token {
		t.Fatal("canonical stage changed operation authority or prematurely finalized")
	}
	if err := os.WriteFile(input.Marker, []byte("staged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Parent must SIGKILL the process after the real durable pin and before
	// any control-plane ACK/reconciliation; normal completion is a failure.
	time.Sleep(time.Minute)
	t.Fatal("parent did not kill staging process")
}

// TestDisposablePDCleanupProcess invokes the actual worker's durable scan.
// The first process is killed after ACK; a fresh process then scans and
// reconciles from the historical accepted event, with no direct Apply call.
func TestDisposablePDCleanupProcess(t *testing.T) {
	if os.Getenv("CCP_PD_KIND_CLEANUP_CHILD") != "1" {
		t.Skip("requires disposable cleanup test parent")
	}
	if os.Getenv("CCP_DISPOSABLE_KIND_SMOKE") != "1" ||
		os.Getenv("CCP_PD_KIND_NAMESPACE") != "ccp-pd-paired-smoke" {
		t.Fatal("requires explicit disposable kind fixture")
	}
	if os.Getenv("DATABASE_URL") != "" || os.Getenv("CCP_PD_KIND_ADMIN_DSN") != "" {
		t.Fatal("cleanup child inherited administrator journal credentials")
	}
	var input struct {
		Owner                                              postgres.PDIntentOwner
		IntentID, Worker, ProviderID, PoolID, Marker, Mode string
	}
	decoder := json.NewDecoder(os.Stdin)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		t.Fatal(err)
	}
	ns := os.Getenv("CCP_PD_KIND_NAMESPACE")
	cfg := Config{
		APIURL: os.Getenv("CCP_PD_KIND_API_URL"), CAPath: os.Getenv("CCP_PD_KIND_CA_PATH"),
		TokenPath: os.Getenv("CCP_PD_KIND_CLEANUP_TOKEN_PATH"), BindingDSN: os.Getenv("CCP_PD_KIND_BINDING_DSN"),
		Namespace: ns, LocalQueue: ns, ResourceClaimTemplateName: "pd-gpu",
		TenantID: input.Owner.TenantID, ProjectID: input.Owner.ProjectID,
		ProviderID: input.ProviderID, PoolID: input.PoolID,
	}
	jobSetName := os.Getenv("CCP_PD_KIND_JOBSET_NAME")
	bootstrapCtx, cancelBootstrap := context.WithTimeout(context.Background(), 10*time.Second)
	repo, db, err := postgres.OpenRestrictedPDCleanupRepository(bootstrapCtx, os.Getenv("CCP_PD_KIND_CLEANUP_JOURNAL_DSN"),
		input.Owner, input.ProviderID, input.PoolID, ns+"/"+jobSetName)
	cancelBootstrap()
	if err != nil {
		t.Fatal("restricted cleanup journal bootstrap failed")
	}
	defer db.Close()
	worker, err := NewCleanupWorker(repo, input.Owner, cfg, input.Worker, jobSetName, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	switch input.Mode {
	case "dispatch":
		page, err := worker.SweepPage(ctx, "", 10)
		if err != nil || len(page) != 1 || page[0].EventID != "pd-cleanup-event-"+input.IntentID ||
			page[0].Err != nil || page[0].Operation.Status != operation.InFlight {
			t.Fatalf("canonical dispatch sweep: %+v %v", page, err)
		}
		if err := os.WriteFile(input.Marker, []byte("deleted\n"), 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		t.Fatal("parent did not kill cleanup process")
	case "recover":
		runCtx, stop := context.WithCancel(ctx)
		defer stop()
		var recovered bool
		err := worker.RunSweep(runCtx, 10, 10*time.Second, 200*time.Millisecond, func(page []CleanupWakeupResult, err error) {
			if err != nil || len(page) != 1 || page[0].EventID != "pd-cleanup-event-"+input.IntentID || page[0].Err != nil {
				t.Fatalf("cleanup recovery sweep: %+v %v", page, err)
			}
			if page[0].Operation.Status == operation.Succeeded {
				recovered = true
				stop()
				return
			}
			if page[0].Operation.Status != operation.Unknown {
				t.Fatalf("unexpected cleanup recovery state: %+v", page[0].Operation)
			}
		})
		if !recovered || err != context.Canceled {
			t.Fatalf("foreground deletion did not converge: %v", err)
		}
		if err := os.WriteFile(input.Marker, []byte("reconciled\n"), 0600); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("unknown cleanup child mode")
	}
}

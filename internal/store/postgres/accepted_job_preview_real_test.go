package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

func TestAcceptedJobPreviewRealDependencies(t *testing.T) {
	dsn := os.Getenv("CCP_PREVIEW_CI_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL and Kubernetes APIs")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ccp_preview_ci" || u.User == nil || u.User.Username() != "agent" {
		t.Fatal("expected disposable DB")
	}
	api, err := url.Parse(os.Getenv("CCP_REAL_ROUTE_API"))
	if err != nil || api.Hostname() != "127.0.0.1" || api.Scheme != "https" {
		t.Fatal("expected disposable TLS API")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	repo, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	p := newCreateWakeupFixture(t, repo, ctx, nil)
	previewPolicy := provider.JobPreviewPolicy{
		TenantID: p.Workload.TenantID, ProjectID: p.Workload.ProjectID, PoolID: p.PoolID, ProviderID: p.ProviderID,
		Image: os.Getenv("CCP_PREVIEW_IMAGE"), ClassID: "gpu-batch", ClassRevision: "v1", ServiceAccount: "batch-preview", MaxCPUMilli: 2000, MaxMemoryBytes: 4 << 30, MaxAccelerators: 2, MaxDurationSeconds: 900,
		Route: provider.KueueQueueRoutePin{ClusterNamespaceUID: os.Getenv("CCP_REAL_ROUTE_ANCHOR"), Namespace: "ccp-route-test", NamespaceUID: os.Getenv("CCP_REAL_ROUTE_NS"),
			LocalQueueName: "ccp-route-lq", LocalQueueUID: os.Getenv("CCP_REAL_ROUTE_LQ"), ClusterQueueName: "ccp-route-cq", ClusterQueueUID: os.Getenv("CCP_REAL_ROUTE_CQ"),
			FlavorName: "ccp-route-flavor", FlavorUID: os.Getenv("CCP_REAL_ROUTE_FLAVOR")},
		// This is an explicit administrator test mapping, NOT hardware
		// inventory or a deployed class policy.
		Accelerator: &provider.JobPreviewAcceleratorMapping{Vendor: "nvidia", Model: "H100", ResourceName: "preview.ccp.example/gpu"},
	}
	reader, err := provider.NewServiceAccountKueueV1Beta2QueueCandidate(api.String(), os.Getenv("CCP_REAL_ROUTE_CA"), os.Getenv("CCP_REAL_ROUTE_TOKEN"))
	if err != nil {
		t.Fatal(err)
	}
	route, err := reader.ReadRouteCandidate(ctx, previewPolicy.Route)
	if err != nil {
		t.Fatal(err)
	}
	render := func(policy provider.JobPreviewPolicy, obs provider.KueueQueueRouteObservation) ([]byte, error) {
		return repo.RenderAcceptedJobPreviewCandidate(ctx, p.Workload.TenantID, p.OperationEventID, policy, obs)
	}
	raw, err := render(previewPolicy, route)
	if err != nil {
		t.Fatal(err)
	}
	var obj struct {
		Spec struct {
			Suspend               bool
			BackoffLimit          *int
			ActiveDeadlineSeconds *int
			Template              struct {
				Spec struct {
					ServiceAccountName           string
					AutomountServiceAccountToken *bool
					Containers                   []struct {
						Image     string
						Resources struct{ Requests, Limits map[string]string }
					}
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	if !obj.Spec.Suspend || len(obj.Spec.Template.Spec.Containers) != 1 || obj.Spec.BackoffLimit == nil || *obj.Spec.BackoffLimit != 0 || obj.Spec.ActiveDeadlineSeconds == nil || *obj.Spec.ActiveDeadlineSeconds != 900 ||
		obj.Spec.Template.Spec.ServiceAccountName != "batch-preview" || obj.Spec.Template.Spec.AutomountServiceAccountToken == nil || *obj.Spec.Template.Spec.AutomountServiceAccountToken {
		t.Fatal("not inert single-container preview")
	}
	c := obj.Spec.Template.Spec.Containers[0]
	if c.Image != previewPolicy.Image || c.Resources.Requests["cpu"] != "2000m" || c.Resources.Requests["memory"] != "4Gi" ||
		c.Resources.Requests["preview.ccp.example/gpu"] != "2" || c.Resources.Limits["preview.ccp.example/gpu"] != "2" || len(c.Resources.Limits) != 3 || c.Resources.Limits["cpu"] != "2000m" || c.Resources.Limits["memory"] != "4Gi" {
		t.Fatalf("lost or changed intent: %+v", c)
	}
	for _, name := range []string{"foreign-project", "foreign-pool", "foreign-provider", "cpu-cap", "memory-cap", "gpu-cap", "no-mapping", "wrong-model", "wrong-resource", "mutable-image", "wrong-queue-pin", "wrong-flavor-observation"} {
		t.Run(name, func(t *testing.T) {
			policy, obs := previewPolicy, route
			switch name {
			case "foreign-project":
				policy.ProjectID = "foreign"
			case "foreign-pool":
				policy.PoolID = "foreign"
			case "foreign-provider":
				policy.ProviderID = "foreign"
			case "cpu-cap":
				policy.MaxCPUMilli = 1999
			case "memory-cap":
				policy.MaxMemoryBytes = (4 << 30) - 1
			case "gpu-cap":
				policy.MaxAccelerators = 1
			case "no-mapping":
				policy.Accelerator = nil
			case "wrong-model":
				policy.Accelerator = &provider.JobPreviewAcceleratorMapping{Vendor: "nvidia", Model: "A100", ResourceName: "preview.ccp.example/gpu"}
			case "wrong-resource":
				policy.Accelerator = &provider.JobPreviewAcceleratorMapping{Vendor: "nvidia", Model: "H100", ResourceName: "cpu"}
			case "mutable-image":
				policy.Image = "registry.k8s.io/pause:3.10"
			case "wrong-queue-pin":
				policy.Route.LocalQueueUID = "foreign-uid"
			case "wrong-flavor-observation":
				obs.ResourceFlavor.UID = "foreign-uid"
			}
			if v, err := render(policy, obs); !errors.Is(err, provider.ErrJobPreviewUnavailable) || len(v) != 0 {
				t.Fatalf("invalid preview: %s %v", v, err)
			}
		})
	}
	// Preserve the exact artifact for independent admin server dry-run in
	// the isolated shell, not by adding a create client to this test.
	out := os.Getenv("CCP_PREVIEW_OUTPUT")
	if !strings.HasSuffix(out, "/ccp-preview.json") {
		t.Fatal("expected test output path")
	}
	if err := os.WriteFile(out, raw, 0600); err != nil {
		t.Fatal(err)
	}
	// Change only durable resource JSON: the original request digest must
	// deny rendering, not silently emit more GPUs.
	if _, err := db.ExecContext(ctx, `UPDATE public.compute_workloads SET normalized_request=jsonb_set(normalized_request,'{resources,accelerators,0,count}','3'::jsonb) WHERE workload_id=$1`, p.Workload.WorkloadID); err != nil {
		t.Fatal(err)
	}
	if v, err := render(previewPolicy, route); !errors.Is(err, ErrAcceptanceIncomplete) || len(v) != 0 {
		t.Fatalf("corrupt intent rendered: %s %v", v, err)
	}
	op, err := repo.GetOperation(ctx, p.Workload.TenantID, p.Operation.ID)
	if err != nil || op.Status != operation.Pending || op.Version != 1 || op.FenceToken != 0 {
		t.Fatalf("render mutated journal: %+v %v", op, err)
	}
	t.Log("durable resource intent -> independently configured test preview; exact real API pin; no Apply, admission, permit or readiness")
}

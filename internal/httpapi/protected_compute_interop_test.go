package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

// TestProtectedComputeInteropProducer exports synthetic acceptance inputs for
// a pinned Guard consumer test. It does not export or verify a real Permit.
func TestProtectedComputeInteropProducer(t *testing.T) {
	principal, _, _, _ := newAcceptanceFixture()
	body := strings.Replace(validCreateBody(), `"compute_profile_ref":`,
		`"authorization":{"guard_operation_id":"guard-001","permit_ref":"fixture-only","action_hash":"sha256:`+strings.Repeat("a", 64)+`","audience":"compute-control-panel"}, "compute_profile_ref":`, 1)
	request, _, digest, err := postgres.DecodeWorkloadCreate([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	createKey := postgres.CreateOperationIdempotencyKey(principal.TenantID, "interop-create")
	create, err := newProtectedComputeCreateCandidate(withWorkloadAuthorizationCorrelation(ctx, createKey), principal, request, digest)
	if err != nil {
		t.Fatal(err)
	}
	delRequest := WorkloadDeleteRequest{
		APIVersion: workloadintent.APIVersion, TenantID: principal.TenantID, ProjectID: request.ProjectID,
		OwnerRef: request.OwnerRef, WorkloadID: "workload-stable", DesiredGeneration: 2, Kind: operation.Delete,
		Authorization: request.Authorization,
	}
	delDigest, err := deleteRequestDigest(delRequest)
	if err != nil {
		t.Fatal(err)
	}
	deleteKey := stableDeleteOperationIdempotencyKey(principal.TenantID, "interop-delete")
	del, err := newProtectedComputeDeleteCandidate(withWorkloadAuthorizationCorrelation(ctx, deleteKey), principal, delRequest, delDigest)
	if err != nil {
		t.Fatal(err)
	}
	var vectors []map[string]string
	for _, c := range []protectedComputeCandidate{create, del} {
		vectors = append(vectors, map[string]string{
			"tenant": c.tenant, "run": c.owner.ResourceID,
			"project_id": c.project, "caller_subject": c.subject,
			"owner_service": c.owner.Service, "owner_resource_type": c.owner.ResourceType,
			"owner_resource_id": c.owner.ResourceID, "operation_kind": string(c.kind),
			"request_digest": c.requestDigest, "operation_correlation": c.correlation,
		})
	}
	if vectors[0]["request_digest"] != "sha256:a4162487e10da2be52364c9b5e7aa74d771040eb83608999733abd5ff618db02" ||
		vectors[1]["request_digest"] != "sha256:925eb6bc3bb0aabecfa6dd2a6e642f77d884d83c7d2b9de9339fd20a6ce53777" ||
		vectors[0]["operation_correlation"] != "workload-create:a054fe302afa64d89180c98b7dea1dc60408ed9241ae3ae07c3187874b4f24a2" ||
		vectors[1]["operation_correlation"] != "workload-delete:441851e2d361f92f77e89ea1da009266c1b6ea1c4dcc3d6faa2c75af7e6b6aa9" {
		t.Fatal("fixed compute intent or correlation drift")
	}
	if path := os.Getenv("CCP_COMPUTE_INTEROP_OUTPUT"); path != "" {
		raw, err := json.Marshal(vectors)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

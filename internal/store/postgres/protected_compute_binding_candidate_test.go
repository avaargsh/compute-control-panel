package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

// Real disposable PG, exact first-caller and request binding. The fixed
// run-001 fixture is only a CCP owner selector, not a Runtime Run or a
// resolved workload class. Provider completion below is a test observation.
func TestDurableComputeBindingInteropPG(t *testing.T) {
	dsn := os.Getenv("CCP_DURABLE_INTEROP_DSN")
	if dsn == "" {
		t.Skip("requires disposable PG")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.User == nil || u.User.Username() != "agent" || u.Path != "/ccp_binding_ci" {
		t.Fatal("expected isolated local database")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	repo, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, a...); err != nil {
			t.Fatal(err)
		}
	}
	tenant, project, runID := "tenant-001", "project-001", "run-001"
	if liveRun := os.Getenv("CCP_DURABLE_RUNTIME_RUN"); liveRun != "" {
		if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`).MatchString(liveRun) {
			t.Fatal("expected canonical Runtime receipt RunID")
		}
		tenant, project, runID = "tenant-1", "project-1", liveRun
	}
	const subject = "spiffe://cluster.local/ns/agent-runtime/sa/runtime"
	const other = "spiffe://cluster.local/ns/agent-runtime/sa/replay"
	for _, sid := range []string{subject, other} {
		exec(`INSERT INTO public.compute_service_identities(spiffe_id,tenant_id,service_name) VALUES($1,$2,'agent-runtime')`, sid, tenant)
		exec(`INSERT INTO public.compute_service_project_grants(spiffe_id,tenant_id,project_id,granted_by) VALUES($1,$2,$3,'fixture-admin')`, sid, tenant, project)
	}
	exec("CREATE ROLE ccp_binding_directory LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS")
	exec("GRANT USAGE ON SCHEMA public TO ccp_binding_directory")
	exec("GRANT SELECT ON public.compute_service_identities,public.compute_service_project_grants TO ccp_binding_directory")
	v := *u
	v.User = url.User("ccp_binding_directory")
	readDB, err := sql.Open("pgx", v.String())
	if err != nil {
		t.Fatal(err)
	}
	defer readDB.Close()
	directory, err := NewRepository(readDB)
	if err != nil {
		t.Fatal(err)
	}
	var login string
	if err := readDB.QueryRowContext(ctx, "SELECT current_user").Scan(&login); err != nil || login != "ccp_binding_directory" {
		t.Fatal("expected independent identity login")
	}
	for _, q := range []string{"SELECT * FROM public.compute_workloads", "UPDATE public.compute_service_identities SET status='REVOKED' WHERE false"} {
		_, err := readDB.ExecContext(ctx, q)
		var e interface{ SQLState() string }
		if !errors.As(err, &e) || e.SQLState() != "42501" {
			t.Fatal("identity login has unrelated privilege")
		}
	}
	// Match the unchanged Guard interop consumer's documented synthetic fixture.
	body := []byte(`{"api_version":"compute.platform/v1","project_id":"project-001","owner_ref":{"service":"agent-runtime","resource_type":"run","resource_id":"run-001"},"compute_profile_ref":{"id":"gpu-inference","revision":"3"},"constraints":{"pool_selector":{"capability":"gpu.h100"},"max_duration_seconds":7200}}`)
	if runID != "run-001" {
		body = []byte(fmt.Sprintf(`{"api_version":"compute.platform/v1","project_id":"project-1","owner_ref":{"service":"agent-runtime","resource_type":"run","resource_id":"%s"},"resources":{"cpu":"2","memory":"4Gi"}}`, runID))
	}
	request, normalized, digest, err := DecodeWorkloadCreate(body)
	if err != nil {
		t.Fatal(err)
	}
	p := registeredAcceptanceFixture(t, repo, ctx, tenant, "interop-create", "unused", "binding-create-event")
	p.Workload.WorkloadID = "workload-stable"
	p.Workload.ProjectID = project
	p.Workload.OwnerResourceID = request.OwnerRef.ResourceID
	if request.ComputeProfileRef != nil {
		p.Workload.ComputeProfileID = request.ComputeProfileRef.ID
		p.Workload.ComputeProfileRevision = request.ComputeProfileRef.Revision
	}
	p.Workload.RequestDigest = digest
	p.Workload.NormalizedRequest = normalized
	p.Operation.WorkloadID = p.Workload.WorkloadID
	p.Operation.IdempotencyKey = CreateOperationIdempotencyKey(tenant, p.Workload.IdempotencyKey)
	p.Operation.RequestDigest, err = CreateOperationIntentDigest(digest)
	if err != nil {
		t.Fatal(err)
	}
	p.Caller = AcceptedCaller{Subject: subject, RequestDigest: digest}
	a, created, err := repo.AcceptWorkload(ctx, p)
	if err != nil || !created {
		t.Fatalf("accept %v %v", created, err)
	}
	assertBinding := func(event string, kind operation.Kind) AcceptedComputeBindingCandidate {
		t.Helper()
		b, err := repo.ReadAcceptedComputeBindingCandidate(ctx, directory, tenant, event, kind)
		if err != nil || b.TenantID != tenant || b.RunSelector != runID || b.Arguments.CallerSubject != subject || b.Arguments.ProjectID != project || b.Arguments.OperationKind != string(kind) {
			t.Fatalf("binding=%+v %v", b, err)
		}
		return b
	}
	denied := func(tenant, event string, kind operation.Kind) {
		t.Helper()
		b, err := repo.ReadAcceptedComputeBindingCandidate(ctx, directory, tenant, event, kind)
		if err == nil || b != (AcceptedComputeBindingCandidate{}) {
			t.Fatalf("expected fail closed %v %v", b, err)
		}
	}
	create := assertBinding(p.OperationEventID, operation.Create)
	q := p
	q.Caller.Subject = other
	if got, created, err := repo.AcceptWorkload(ctx, q); err != nil || created || got.Operation.ID != a.Operation.ID {
		t.Fatal("exact replay drift")
	}
	if assertBinding(p.OperationEventID, operation.Create) != create {
		t.Fatal("current replay subject overwritten")
	}
	denied("tenant-foreign", p.OperationEventID, operation.Create)
	denied(tenant, p.OperationEventID, operation.Delete)
	// Original identity revoked while the other valid service subject remains active.
	exec("UPDATE public.compute_service_project_grants SET status='REVOKED' WHERE spiffe_id=$1 AND project_id=$2", subject, project)
	denied(tenant, p.OperationEventID, operation.Create)
	if _, err := directory.ResolveWorkloadPrincipal(ctx, other); err != nil {
		t.Fatal("other identity should remain active")
	}
	exec("UPDATE public.compute_service_project_grants SET status='ACTIVE' WHERE spiffe_id=$1 AND project_id=$2", subject, project)
	if assertBinding(p.OperationEventID, operation.Create) != create {
		t.Fatal("grant restore changed binding")
	}
	exec("UPDATE public.compute_service_identities SET status='REVOKED' WHERE spiffe_id=$1", subject)
	denied(tenant, p.OperationEventID, operation.Create)
	exec("UPDATE public.compute_service_identities SET status='ACTIVE' WHERE spiffe_id=$1", subject)
	// Simulated resource-present observation drives original real PG recovery; no actual provider.
	source := reconcileDeleteFixture(t, repo, ctx, a.Operation, operation.ResourcePresent)
	denied(tenant, p.OperationEventID, operation.Create) // not PENDING
	del := AcceptWorkloadDeleteParams{Scope: WorkloadDeleteScope{ProjectID: project, OwnerService: "agent-runtime", OwnerResourceType: "run", OwnerResourceID: runID}, CreateOperationID: source.ID,
		WorkloadEventID: "binding-workload-delete-event", OperationEventID: "binding-operation-delete-event", CorrelationID: "binding-delete", RequestKey: "interop-delete",
		Operation: operation.Operation{ID: "binding-delete-operation", TenantID: tenant, WorkloadID: a.Workload.WorkloadID, ProviderID: a.Allocation.ProviderID, IdempotencyKey: DeleteOperationIdempotencyKey(tenant, "interop-delete"), Generation: 2, Version: 1, Kind: operation.Delete, Status: operation.Pending, TargetResourceID: source.ProviderResourceID, TargetResourceUID: source.ProviderResourceUID}}
	del.Caller.Subject = subject
	del.Caller.RequestDigest, err = scopedDeleteRequestDigest(del.Scope, del.Operation)
	if err != nil {
		t.Fatal(err)
	}
	del.Operation.RequestDigest, err = DeleteOperationIntentDigest(del.Caller.RequestDigest, source)
	if err != nil {
		t.Fatal(err)
	}
	bad := del
	bad.Operation.IdempotencyKey = DeleteOperationIdempotencyKey(tenant, "different")
	if _, created, err := repo.AcceptWorkloadDelete(ctx, bad); created || !errors.Is(err, operation.ErrInvalid) {
		t.Fatalf("correlation mismatch %v %v", created, err)
	}
	if _, created, err := repo.AcceptWorkloadDelete(ctx, del); !created || err != nil {
		t.Fatalf("delete acceptance %v %v", created, err)
	}
	deletion := assertBinding(del.OperationEventID, operation.Delete)
	// Current projection invalid -> no protected comparison input, even though the
	// historical DELETE event and first caller are still readable.
	exec("UPDATE public.compute_allocations SET phase='PENDING' WHERE tenant_id=$1 AND allocation_id=$2", tenant, a.Allocation.AllocationID)
	denied(tenant, del.OperationEventID, operation.Delete)
	exec("UPDATE public.compute_allocations SET phase='RELEASING' WHERE tenant_id=$1 AND allocation_id=$2", tenant, a.Allocation.AllocationID)
	if assertBinding(del.OperationEventID, operation.Delete) != deletion {
		t.Fatal("restored projection drift")
	}
	// Historical ordinary records without provenance are not recovered from current identity.
	legacy := newCreateWakeupFixture(t, repo, ctx, nil)
	denied(legacy.Workload.TenantID, legacy.OperationEventID, operation.Create)
	// Cross-check actual durable producer output against existing independent Guard vectors.
	type vector struct {
		Tenant string `json:"tenant"`
		Run    string `json:"run"`
		ProtectedComputeBindingArguments
	}
	out := []vector{{create.TenantID, create.RunSelector, create.Arguments}, {deletion.TenantID, deletion.RunSelector, deletion.Arguments}}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "permit_ref") || strings.Contains(string(raw), "action_hash") {
		t.Fatal("transient authorization leaked")
	}
	path := os.Getenv("CCP_DURABLE_INTEROP_OUTPUT")
	if path == "" {
		t.Fatal("expected evidence output path")
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Log("actual PG binding evidence, independently restricted directory, revoked first caller denied, wrong correlation and stale projection denied; no Run/Claim authority or provider effect")
}

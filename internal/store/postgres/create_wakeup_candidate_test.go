package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

func newCreateWakeupFixture(t *testing.T, repo *Repository, ctx context.Context, alter func(*AcceptWorkloadParams)) AcceptWorkloadParams {
	t.Helper()
	p := registeredAcceptanceFixture(t, repo, ctx, "tenant-wakeup-"+randomSuffix(t), "request-"+randomSuffix(t), "unused", "event-create-"+randomSuffix(t))
	// Use the exact v1 typed canonical wire shape, not the generic
	// repository fixture's legacy gpu_count field.
	p.Workload.NormalizedRequest = json.RawMessage(`{"api_version":"compute.platform/v1","project_id":"project-int-1","owner_ref":{"service":"agent-runtime","resource_type":"run","resource_id":"run-int-1"},"resources":{"cpu":"2","memory":"4Gi","accelerators":[{"vendor":"nvidia","model":"H100","count":2}]}}`)
	p.Workload.RequestDigest = testDigest(p.Workload.NormalizedRequest)
	p.Operation.IdempotencyKey = CreateOperationIdempotencyKey(p.Workload.TenantID, p.Workload.IdempotencyKey)
	var err error
	p.Operation.RequestDigest, err = CreateOperationIntentDigest(p.Workload.RequestDigest)
	if err != nil {
		t.Fatal(err)
	}
	if alter != nil {
		alter(&p)
	}
	if _, created, err := repo.AcceptWorkload(ctx, p); err != nil || !created {
		t.Fatalf("accept created=%t err=%v", created, err)
	}
	return p
}

func TestAcceptedCreateWakeupCandidatePostgres(t *testing.T) {
	db := openIntegrationDB(t)
	repo, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	exec := func(t *testing.T, query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	fixture := func(t *testing.T, alter func(*AcceptWorkloadParams)) AcceptWorkloadParams {
		return newCreateWakeupFixture(t, repo, ctx, alter)
	}
	t.Run("exact_read_only_repeat_after_publication", func(t *testing.T) {
		p := fixture(t, nil)
		for i := 0; i < 2; i++ {
			got, err := repo.GetAcceptedCreateWakeup(ctx, p.Workload.TenantID, p.OperationEventID)
			if err != nil || got.Acceptance.Operation.ID != p.Operation.ID ||
				got.Acceptance.Allocation.AllocationID != p.AllocationID ||
				got.Acceptance.WorkloadEventID != p.Workload.EventID ||
				got.Provider.ProviderID != p.ProviderID || got.Provider.State != ProviderRegistered ||
				got.Intent.Authorization != nil || got.Intent.Resources == nil ||
				len(got.Intent.Resources.Accelerators) != 1 || got.Intent.Resources.Accelerators[0].Count != 2 {
				t.Fatalf("wake up: %+v %v", got, err)
			}
			exec(t, "UPDATE public.compute_outbox_events SET delivery_state='PUBLISHED',published_at=clock_timestamp() WHERE event_id=$1", p.OperationEventID)
		}
		op, err := repo.GetOperation(ctx, p.Workload.TenantID, p.Operation.ID)
		if err != nil || op.Status != operation.Pending || op.Version != 1 || op.FenceToken != 0 {
			t.Fatalf("read mutated operation: %+v %v", op, err)
		}
	})
	t.Run("tenant_or_event_not_found", func(t *testing.T) {
		p := fixture(t, nil)
		for _, pair := range [][2]string{{"foreign-tenant", p.OperationEventID}, {p.Workload.TenantID, p.Workload.EventID}, {p.Workload.TenantID, "missing"}} {
			if _, err := repo.GetAcceptedCreateWakeup(ctx, pair[0], pair[1]); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("unexpected result: %v", err)
			}
		}
	})
	for _, tc := range []struct {
		name, sql string
		want      error
	}{
		{"recorded_not_accepted", "UPDATE public.compute_outbox_events SET event_type='compute.operation.recorded.v1' WHERE event_id=$1", sql.ErrNoRows},
		{"pd_staged_not_accepted", "UPDATE public.compute_outbox_events SET event_type='compute.pd.operation.staged.v1' WHERE event_id=$1", sql.ErrNoRows},
		{"wrong_event_digest", "UPDATE public.compute_outbox_events SET payload=jsonb_set(payload,'{request_digest}',to_jsonb('sha256:wrong'::text)) WHERE event_id=$1", ErrAcceptanceIncomplete},
		{"wrong_causal_link", "UPDATE public.compute_outbox_events SET causation_id='missing-causal-event' WHERE event_id=$1", ErrAcceptanceIncomplete},
		{"wrong_correlation", "UPDATE public.compute_outbox_events SET correlation_id='unrelated' WHERE event_id=$1", ErrAcceptanceIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := fixture(t, nil)
			exec(t, tc.sql, p.OperationEventID)
			if _, err := repo.GetAcceptedCreateWakeup(ctx, p.Workload.TenantID, p.OperationEventID); !errors.Is(err, tc.want) {
				t.Fatalf("want %v got %v", tc.want, err)
			}
		})
	}
	t.Run("changed_durable_resource_body", func(t *testing.T) {
		p := fixture(t, nil)
		exec(t, `UPDATE public.compute_workloads SET normalized_request=jsonb_set(normalized_request,'{resources,accelerators,0,count}','3'::jsonb) WHERE workload_id=$1`, p.Workload.WorkloadID)
		if _, err := repo.GetAcceptedCreateWakeup(ctx, p.Workload.TenantID, p.OperationEventID); !errors.Is(err, ErrAcceptanceIncomplete) {
			t.Fatalf("want tampered intent deny got %v", err)
		}
	})
	for _, tc := range []struct{ name, sql string }{
		{"changed_project_column", `UPDATE public.compute_workloads SET project_id='different-project' WHERE workload_id=$1`},
		{"changed_owner_column", `UPDATE public.compute_workloads SET owner_resource_id='different-run' WHERE workload_id=$1`},
		{"changed_owner_kind", `UPDATE public.compute_workloads SET owner_service='sandbox-provider',owner_resource_type='sandbox-claim' WHERE workload_id=$1`},
		{"new_profile_columns", `UPDATE public.compute_workloads SET compute_profile_id='unverified-profile',compute_profile_revision='99' WHERE workload_id=$1`},
		{"unknown_field", `UPDATE public.compute_workloads SET normalized_request=normalized_request||'{"unexpected":true}'::jsonb WHERE workload_id=$1`},
		{"oversized_stored_json", `UPDATE public.compute_workloads SET normalized_request=normalized_request||jsonb_build_object('unexpected',repeat('x',4194305)) WHERE workload_id=$1`},
		{"old_api_version", `UPDATE public.compute_workloads SET normalized_request=jsonb_set(normalized_request,'{api_version}','"compute.platform/v0"'::jsonb) WHERE workload_id=$1`},
		{"invalid_gpu_count", `UPDATE public.compute_workloads SET normalized_request=jsonb_set(normalized_request,'{resources,accelerators,0,count}','"many"'::jsonb) WHERE workload_id=$1`},
		{"explicit_null", `UPDATE public.compute_workloads SET normalized_request=normalized_request||'{"constraints":null}'::jsonb WHERE workload_id=$1`},
		{"noncanonical_alias_same_typed_digest", `UPDATE public.compute_workloads SET normalized_request=(normalized_request-'resources')||jsonb_build_object('Resources',normalized_request->'resources') WHERE workload_id=$1`},
		{"persisted_authorization_same_typed_digest", `UPDATE public.compute_workloads SET normalized_request=normalized_request||jsonb_build_object('authorization',jsonb_build_object('guard_operation_id','fixture','permit_ref','fixture','action_hash','sha256:'||repeat('a',64),'audience','compute-control-panel')) WHERE workload_id=$1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := fixture(t, nil)
			exec(t, tc.sql, p.Workload.WorkloadID)
			got, err := repo.GetAcceptedCreateWakeup(ctx, p.Workload.TenantID, p.OperationEventID)
			if !errors.Is(err, ErrAcceptanceIncomplete) || got.Intent.Resources != nil || got.Intent.Authorization != nil {
				t.Fatalf("want fail-closed empty intent got err=%v", err)
			}
		})
	}
	t.Run("exact_profile_then_changed_revision", func(t *testing.T) {
		p := fixture(t, func(p *AcceptWorkloadParams) {
			p.Workload.ComputeProfileID = "profile-h100"
			p.Workload.ComputeProfileRevision = "3"
			p.Workload.NormalizedRequest = json.RawMessage(`{"api_version":"compute.platform/v1","project_id":"project-int-1","owner_ref":{"service":"agent-runtime","resource_type":"run","resource_id":"run-int-1"},"compute_profile_ref":{"id":"profile-h100","revision":"3"}}`)
			p.Workload.RequestDigest = testDigest(p.Workload.NormalizedRequest)
			var err error
			p.Operation.RequestDigest, err = CreateOperationIntentDigest(p.Workload.RequestDigest)
			if err != nil {
				t.Fatal(err)
			}
		})
		got, err := repo.GetAcceptedCreateWakeup(ctx, p.Workload.TenantID, p.OperationEventID)
		if err != nil || got.Intent.ComputeProfileRef == nil || got.Intent.ComputeProfileRef.Revision != "3" || got.Intent.Resources != nil {
			t.Fatalf("exact profile was not recovered: %v", err)
		}
		exec(t, "UPDATE public.compute_workloads SET compute_profile_revision='4' WHERE workload_id=$1", p.Workload.WorkloadID)
		if _, err := repo.GetAcceptedCreateWakeup(ctx, p.Workload.TenantID, p.OperationEventID); !errors.Is(err, ErrAcceptanceIncomplete) {
			t.Fatalf("want profile mismatch got %v", err)
		}
	})
	t.Run("digest_not_bound_to_workload", func(t *testing.T) {
		p := fixture(t, func(p *AcceptWorkloadParams) {
			p.Operation.RequestDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		})
		if _, err := repo.GetAcceptedCreateWakeup(ctx, p.Workload.TenantID, p.OperationEventID); !errors.Is(err, ErrIdempotencyConflict) {
			t.Fatalf("want digest conflict got %v", err)
		}
	})
	t.Run("reserved_pd_id_even_if_event_matches", func(t *testing.T) {
		p := fixture(t, func(p *AcceptWorkloadParams) { p.Operation.ID = "pd-operation-" + randomSuffix(t) })
		if _, err := repo.GetAcceptedCreateWakeup(ctx, p.Workload.TenantID, p.OperationEventID); !errors.Is(err, ErrAcceptanceIncomplete) {
			t.Fatalf("want PD deny got %v", err)
		}
	})
	t.Run("stale_workload_generation", func(t *testing.T) {
		p := fixture(t, nil)
		exec(t, "UPDATE public.compute_workloads SET desired_generation=2 WHERE workload_id=$1", p.Workload.WorkloadID)
		if _, err := repo.GetAcceptedCreateWakeup(ctx, p.Workload.TenantID, p.OperationEventID); !errors.Is(err, operation.ErrStale) {
			t.Fatalf("want stale got %v", err)
		}
	})
	t.Run("draining_after_acceptance", func(t *testing.T) {
		p := fixture(t, nil)
		if _, err := repo.BeginProviderDrain(ctx, p.ProviderID, 1, "PLANNED_MAINTENANCE"); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.GetAcceptedCreateWakeup(ctx, p.Workload.TenantID, p.OperationEventID); !errors.Is(err, ErrProviderDraining) {
			t.Fatalf("want drain deny got %v", err)
		}
	})
	t.Run("leased_not_new_wakeup", func(t *testing.T) {
		p := fixture(t, nil)
		if _, err := repo.ClaimOperation(ctx, p.Workload.TenantID, p.Operation.ID, 1, "fixture-worker", time.Minute); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.GetAcceptedCreateWakeup(ctx, p.Workload.TenantID, p.OperationEventID); !errors.Is(err, operation.ErrStale) {
			t.Fatalf("want lease deny got %v", err)
		}
	})
}

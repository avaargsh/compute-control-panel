import { expect, it } from "vitest";
import { projectWorkloadDetail } from "./workload-detail";

const scope = { projectID: "project-a", workloadID: "workload-a" };
const payload = {
  workload: { workload_id: "workload-a", project_id: "project-a", desired_generation: 2, version: 4, desired_state: "DELETE_REQUESTED", observed_phase: "RELEASING", latest_allocation_id: "allocation-a", created_at: "2026-12-04T00:00:00Z", updated_at: "2026-12-04T00:01:00Z" },
  allocations: [{ allocation_id: "allocation-a", provider_id: "provider-a", pool_id: "pool-a", desired_generation: 1, phase: "RELEASING", version: 2 }],
  operations: [{ compute_operation_id: "op-a", provider_id: "provider-a", operation_kind: "DELETE", desired_generation: 2, version: 3, status: "SUCCEEDED" }],
  history_truncated: false,
};

it("keeps workload, allocation and operation state separate; success does not establish release", () => {
  const result = projectWorkloadDetail(payload, scope);
  expect(result.workload.observed_phase).toBe("RELEASING");
  expect(result.allocations[0].phase).toBe("RELEASING");
  expect(result.operations[0].status).toBe("SUCCEEDED");
  expect(result.executionEvidence.release).toBe("UNKNOWN");
  expect(result.executionEvidence.running).toBe("UNKNOWN");
});
it("retains older unknown operations and history truncation without guessing current allocation", () => {
  const result = projectWorkloadDetail({ ...payload, allocations: [], history_truncated: true, operations: [{ ...payload.operations[0], desired_generation: 1, status: "UNKNOWN" }] }, scope);
  expect(result.history_truncated).toBe(true);
  expect(result.latestAllocation).toBe(undefined);
  expect(result.operations[0].status).toBe("UNKNOWN");
  expect(result.operations[0].desired_generation).toBe(1);
});
it("rejects mismatched workload or project scope", () => {
  expect(() => projectWorkloadDetail(payload, { ...scope, projectID: "other" })).toThrow();
  expect(() => projectWorkloadDetail(payload, { ...scope, workloadID: "other" })).toThrow();
});
it("rejects invalid and unsafe numeric versions", () => {
  for (const version of [0, -1, 1.5, Number.MAX_SAFE_INTEGER + 1, "2"]) {
    expect(() => projectWorkloadDetail({ ...payload, workload: { ...payload.workload, version } }, scope)).toThrow();
  }
});
it("rejects repeated identities and future-generation history", () => {
  expect(() => projectWorkloadDetail({ ...payload, allocations: [...payload.allocations, ...payload.allocations] }, scope)).toThrow();
  expect(() => projectWorkloadDetail({ ...payload, operations: [...payload.operations, ...payload.operations] }, scope)).toThrow();
  expect(() => projectWorkloadDetail({ ...payload, operations: [{ ...payload.operations[0], desired_generation: 3 }] }, scope)).toThrow();
});
it("rejects malformed history and flags", () => {
  for (const operations of [null, {}, Array(101).fill(payload.operations[0]), [{ ...payload.operations[0], cleanup_required: "true" }]]) {
    expect(() => projectWorkloadDetail({ ...payload, operations }, scope)).toThrow();
  }
});
it("does not infer a phase from an undocumented status", () => {
  const result = projectWorkloadDetail({ ...payload, workload: { ...payload.workload, observed_phase: "RUNNING" }, operations: [{ ...payload.operations[0], status: "NEW_STATUS" }] }, scope);
  expect(result.workload.observed_phase).toBe("UNKNOWN");
  expect(result.operations[0].status).toBe("UNKNOWN");
  expect(result.executionEvidence.running).toBe("UNKNOWN");
});
it("projects only exposed fields and resolves latest allocation by exact ID", () => {
  const result = projectWorkloadDetail({ ...payload, workload: { ...payload.workload, tenant_id: "not-in-view" }, operations: [{ ...payload.operations[0], lease_owner: "not-in-view" }] }, scope);
  expect(result.latestAllocation?.pool_id).toBe("pool-a");
  expect("tenant_id" in result.workload).toBe(false);
  expect("lease_owner" in result.operations[0]).toBe(false);
});

it("distinguishes a resolved latest allocation from an absent reference", () => {
  expect(projectWorkloadDetail(payload, scope).latestAllocationEvidence).toBe("PRESENT");
  const result = projectWorkloadDetail({ ...payload, workload: { ...payload.workload, latest_allocation_id: undefined }, allocations: [] }, scope);
  expect(result.latestAllocationEvidence).toBe("NOT_REFERENCED");
  expect(result.executionEvidence.release).toBe("UNKNOWN");
});
it("distinguishes truncated history from a missing referenced allocation", () => {
  expect(projectWorkloadDetail({ ...payload, allocations: [], history_truncated: true }, scope).latestAllocationEvidence).toBe("HISTORY_TRUNCATED");
  expect(projectWorkloadDetail({ ...payload, allocations: [] }, scope).latestAllocationEvidence).toBe("REFERENCE_UNVERIFIED");
});

it("rejects non-RFC3339 or impossible persisted timestamps", () => {
  for (const created_at of ["2026", "2026-12-04", "2026-12-04T00:00:00", "2026-02-30T00:00:00Z", "2026-12-04T24:00:00Z"]) {
    expect(() => projectWorkloadDetail({ ...payload, workload: { ...payload.workload, created_at } }, scope)).toThrow();
  }
});
it("rejects a persisted update preceding creation even within a millisecond", () => {
  const workload = { ...payload.workload, created_at: "2026-12-04T00:00:00.123456789Z", updated_at: "2026-12-04T00:00:00.123456788Z" };
  expect(() => projectWorkloadDetail({ ...payload, workload }, scope)).toThrow();
});
it("preserves Go RFC3339Nano timestamps and equivalent offsets", () => {
  const workload = { ...payload.workload, created_at: "2026-12-04T00:00:00.123456789Z", updated_at: "2026-12-04T08:00:00.123456789+08:00" };
  const result = projectWorkloadDetail({ ...payload, workload }, scope);
  expect(result.workload.created_at).toBe(workload.created_at);
  expect(result.workload.updated_at).toBe(workload.updated_at);
});

// Serialized by workload_read.go (blob 1690440c4f415afc202ca23099246c5e7da75d10)
// with disposable injected dependencies; not a live deployment or hardware record.
it("consumes Go handler JSON with trimmed fractional seconds and omitted flags", () => {
  const wire = JSON.parse(`{"workload":{"workload_id":"workload-a","project_id":"project-a","desired_generation":2,"version":4,"desired_state":"DELETE_REQUESTED","observed_phase":"RELEASING","latest_allocation_id":"allocation-a","created_at":"2026-12-04T00:00:00.123456789Z","updated_at":"2026-12-04T00:00:00.12345679Z"},"allocations":[{"allocation_id":"allocation-a","provider_id":"provider-a","pool_id":"pool-a","desired_generation":1,"phase":"RELEASING","version":2}],"operations":[{"compute_operation_id":"op-create","allocation_id":"allocation-a","provider_id":"provider-a","operation_kind":"CREATE","desired_generation":1,"version":2,"status":"UNKNOWN","reconcile_required":true},{"compute_operation_id":"op-delete","provider_id":"provider-a","operation_kind":"DELETE","desired_generation":2,"version":3,"status":"SUCCEEDED"}],"history_truncated":false}`);
  const view = projectWorkloadDetail(wire, scope);
  expect(view.workload.updated_at).toBe("2026-12-04T00:00:00.12345679Z");
  expect(view.latestAllocationEvidence).toBe("PRESENT");
  expect(view.operations[0].status).toBe("UNKNOWN");
  expect(view.operations[0].reconcile_required).toBe(true);
  expect(view.operations[1].allocation_id).toBe(undefined);
  expect(view.operations[1].cleanup_required).toBe(false);
  expect(view.operations[1].status).toBe("SUCCEEDED");
  expect(view.executionEvidence.release).toBe("UNKNOWN");
});

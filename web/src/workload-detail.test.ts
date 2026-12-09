import { it } from "vitest";
import assert from "node:assert/strict";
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
  assert.equal(result.workload.observed_phase, "RELEASING");
  assert.equal(result.allocations[0].phase, "RELEASING");
  assert.equal(result.operations[0].status, "SUCCEEDED");
  assert.equal(result.executionEvidence.release, "UNKNOWN");
  assert.equal(result.executionEvidence.running, "UNKNOWN");
});
it("retains older unknown operations and history truncation without guessing current allocation", () => {
  const result = projectWorkloadDetail({ ...payload, allocations: [], history_truncated: true, operations: [{ ...payload.operations[0], desired_generation: 1, status: "UNKNOWN" }] }, scope);
  assert.equal(result.history_truncated, true);
  assert.equal(result.latestAllocation, undefined);
  assert.equal(result.operations[0].status, "UNKNOWN");
  assert.equal(result.operations[0].desired_generation, 1);
});
it("rejects mismatched workload or project scope", () => {
  assert.throws(() => projectWorkloadDetail(payload, { ...scope, projectID: "other" }));
  assert.throws(() => projectWorkloadDetail(payload, { ...scope, workloadID: "other" }));
});
it("rejects invalid and unsafe numeric versions", () => {
  for (const version of [0, -1, 1.5, Number.MAX_SAFE_INTEGER + 1, "2"]) {
    assert.throws(() => projectWorkloadDetail({ ...payload, workload: { ...payload.workload, version } }, scope));
  }
});
it("rejects repeated identities and future-generation history", () => {
  assert.throws(() => projectWorkloadDetail({ ...payload, allocations: [...payload.allocations, ...payload.allocations] }, scope));
  assert.throws(() => projectWorkloadDetail({ ...payload, operations: [...payload.operations, ...payload.operations] }, scope));
  assert.throws(() => projectWorkloadDetail({ ...payload, operations: [{ ...payload.operations[0], desired_generation: 3 }] }, scope));
});
it("rejects malformed history and flags", () => {
  for (const operations of [null, {}, Array(101).fill(payload.operations[0]), [{ ...payload.operations[0], cleanup_required: "true" }]]) {
    assert.throws(() => projectWorkloadDetail({ ...payload, operations }, scope));
  }
});
it("does not infer a phase from an undocumented status", () => {
  const result = projectWorkloadDetail({ ...payload, workload: { ...payload.workload, observed_phase: "RUNNING" }, operations: [{ ...payload.operations[0], status: "NEW_STATUS" }] }, scope);
  assert.equal(result.workload.observed_phase, "UNKNOWN");
  assert.equal(result.operations[0].status, "UNKNOWN");
  assert.equal(result.executionEvidence.running, "UNKNOWN");
});
it("projects only exposed fields and resolves latest allocation by exact ID", () => {
  const result = projectWorkloadDetail({ ...payload, workload: { ...payload.workload, tenant_id: "not-in-view" }, operations: [{ ...payload.operations[0], lease_owner: "not-in-view" }] }, scope);
  assert.equal(result.latestAllocation?.pool_id, "pool-a");
  assert.equal("tenant_id" in result.workload, false);
  assert.equal("lease_owner" in result.operations[0], false);
});

it("distinguishes a resolved latest allocation from an absent reference", () => {
  assert.equal(projectWorkloadDetail(payload, scope).latestAllocationEvidence, "PRESENT");
  const result = projectWorkloadDetail({ ...payload, workload: { ...payload.workload, latest_allocation_id: undefined }, allocations: [] }, scope);
  assert.equal(result.latestAllocationEvidence, "NOT_REFERENCED");
  assert.equal(result.executionEvidence.release, "UNKNOWN");
});
it("distinguishes truncated history from a missing referenced allocation", () => {
  assert.equal(projectWorkloadDetail({ ...payload, allocations: [], history_truncated: true }, scope).latestAllocationEvidence, "HISTORY_TRUNCATED");
  assert.equal(projectWorkloadDetail({ ...payload, allocations: [] }, scope).latestAllocationEvidence, "REFERENCE_UNVERIFIED");
});

import { expect, it } from "vitest";
import { observationIdentity, validateSnapshot, ObservationConflictError, type ObservationItem } from "./observation";

const report: ObservationItem = {
  project_id: "project-a",
  resource: { cluster_id: "cluster/a", namespace: "b", kind: "NodeGPUResource", name: "worker-01", node_uid: "node-1", resource_version: "42" },
  status: "UNKNOWN",
  source: "kubernetes/core/v1/node.status",
  observed_at: "2026-12-03T23:59:00Z",
  expires_at: "2026-12-04T00:01:00Z",
};

function snapshot(items: ObservationItem[]) {
  return { data_mode: "live", generated_at: report.observed_at, items };
}

it("gives different render identities to distinct accepted tuples even with separators", () => {
  const other = { ...report, resource: { ...report.resource, cluster_id: "cluster", namespace: "a/b" } };
  expect(validateSnapshot(snapshot([report, other])).items).toHaveLength(2);
  expect(observationIdentity(report)).not.toBe(observationIdentity(other));
});

it("retains logical identity when observation revision or node UID changes", () => {
  const refreshed = { ...report, resource: { ...report.resource, node_uid: "node-2", resource_version: "43" } };
  expect(observationIdentity(report)).toBe(observationIdentity(refreshed));
  expect(() => validateSnapshot(snapshot([report, refreshed]))).toThrow(ObservationConflictError);
});

it("normalizes omitted and empty namespace to the same logical identity", () => {
  const omitted = { ...report, resource: { ...report.resource, namespace: undefined } };
  const empty = { ...report, resource: { ...report.resource, namespace: "" } };
  expect(observationIdentity(omitted)).toBe(observationIdentity(empty));
  expect(() => validateSnapshot(snapshot([omitted, empty]))).toThrow(ObservationConflictError);
});

it("does not combine observations belonging to different projects", () => {
  const other = { ...report, project_id: "project-b" };
  expect(observationIdentity(report)).not.toBe(observationIdentity(other));
});

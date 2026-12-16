import { expect, it } from "vitest";
import { deriveGPUReportEvidence, type ObservationItem } from "./observation";

const report: ObservationItem = {
  project_id: "project-a",
  resource: { cluster_id: "cluster-a", kind: "NodeGPUResource", name: "worker-01", node_uid: "node-uid", resource_version: "42" },
  reported_quantity: { resource_name: "nvidia.com/gpu", capacity: "0", allocatable: "" },
  status: "UNKNOWN",
  source: "kubernetes/core/v1/node.status",
  source_revision: "42",
  reason_code: "NODE_ALLOCATABLE_NOT_FREE_CAPACITY",
  message: "reported quantity only",
  observed_at: "2026-12-03T23:59:00Z",
  expires_at: "2026-12-04T00:01:00Z",
};

it("preserves an explicit zero even when the other counter is unverified", () => {
  const evidence = deriveGPUReportEvidence(report);
  expect(evidence.capacity).toBe("0");
  expect(evidence.allocatable).toBe("未上报或无效");
  expect(evidence.quantity.kind).toBe("UNVERIFIED");
});

it("preserves raw conflicting quantities without claiming free devices", () => {
  const evidence = deriveGPUReportEvidence({ ...report, reported_quantity: { resource_name: "nvidia.com/gpu", capacity: "00", allocatable: "2" } });
  expect(evidence.capacity).toBe("00");
  expect(evidence.allocatable).toBe("2");
  expect(evidence.quantity.kind).toBe("CONFLICT");
});

it("exposes only supplied provenance and diagnostic strings", () => {
  const evidence = deriveGPUReportEvidence(report);
  expect(evidence.source).toBe(report.source);
  expect(evidence.sourceRevision).toBe("42");
  expect(evidence.reasonCode).toBe(report.reason_code);
  expect(evidence.message).toBe(report.message);
});

it("leaves missing evidence explicitly unavailable", () => {
  const evidence = deriveGPUReportEvidence({ ...report, reported_quantity: undefined, source_revision: undefined, reason_code: "", message: undefined });
  expect(evidence.capacity).toBe("未上报或无效");
  expect(evidence.allocatable).toBe("未上报或无效");
  expect(evidence.quantity.kind).toBe("UNVERIFIED");
  expect(evidence.sourceRevision).toBe("未上报");
  expect(evidence.reasonCode).toBe("未上报");
  expect(evidence.message).toBe("未上报");
});

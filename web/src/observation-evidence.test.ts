import { expect, it } from "vitest";
import { deriveDisplayStatus, deriveFreshness, validateSnapshot, type ObservationItem } from "./observation";

const now = new Date("2026-12-04T00:00:00Z");
const item: ObservationItem = {
  project_id: "project-a",
  resource: { cluster_id: "cluster-a", kind: "Node", name: "worker-01" },
  status: "AVAILABLE",
  source: "kubernetes/core/v1/node.status",
  observed_at: "2026-12-03T23:59:00Z",
  expires_at: "2026-12-04T00:01:00Z",
};

function snapshot(overrides: Record<string, unknown> = {}) {
  return { data_mode: "live", generated_at: now.toISOString(), items: [{ ...item, ...overrides }] };
}

for (const field of ["reason_code", "message", "source_revision"]) {
  for (const value of [null, {}, [], 42, true]) {
    it(`rejects malformed ${field}: ${JSON.stringify(value)}`, () => {
      expect(() => validateSnapshot(snapshot({ [field]: value }))).toThrow("invalid observation item");
    });
  }
}

it("preserves valid and omitted optional evidence", () => {
  const valid = snapshot({ reason_code: "NODE_READY", message: "ready", source_revision: "42" });
  expect(validateSnapshot(valid)).toEqual(valid);
  expect(validateSnapshot(snapshot())).toEqual(snapshot());
});

it("marks an invalid evaluation clock UNKNOWN instead of AVAILABLE", () => {
  expect(deriveFreshness(item, new Date(NaN))).toBe("UNKNOWN");
  expect(deriveDisplayStatus(item, new Date(NaN))).toBe("UNKNOWN");
});

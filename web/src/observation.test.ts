import { describe, expect, it } from "vitest";
import {
  deriveDisplayStatus,
  deriveFreshness,
  deriveQuantityState,
  logicalKey,
  ObservationConflictError,
  validateSnapshot,
  type ObservationItem,
  type ObservationSnapshot,
} from "./observation";

const now = new Date("2026-12-04T00:00:00.000Z");

function item(overrides: Partial<ObservationItem> = {}): ObservationItem {
  return {
    project_id: "project-a",
    resource: {
      cluster_id: "cluster-a",
      kind: "Node",
      name: "worker-01",
      uid: "node-uid-01",
      resource_version: "42",
    },
    status: "AVAILABLE",
    source: "kubernetes/core/v1/node.status",
    observed_at: "2026-12-03T23:59:00.000Z",
    expires_at: "2026-12-04T00:01:00.000Z",
    ...overrides,
  };
}

function snapshot(items: ObservationItem[]): ObservationSnapshot {
  return {
    data_mode: "live",
    generated_at: "2026-12-04T00:00:00.000Z",
    items,
  };
}

describe("observation freshness and display semantics", () => {
  it("marks an observation stale at its exact expiry boundary", () => {
    const value = item();
    expect(deriveFreshness(value, new Date(value.expires_at))).toBe("STALE");
    expect(deriveDisplayStatus(value, new Date(value.expires_at))).toBe("STALE");
  });

  it("does not render missing, invalid or future observation times as healthy", () => {
    expect(deriveFreshness(item({ observed_at: "" }), now)).toBe("UNKNOWN");
    expect(deriveFreshness(item({ expires_at: "not-a-time" }), now)).toBe("UNKNOWN");
    expect(deriveFreshness(item({ observed_at: "2026-12-04T00:01:00.000Z" }), now)).toBe("UNKNOWN");
  });

  it("never treats a Node-reported GPU quantity as an AVAILABLE physical device", () => {
    const gpu = item({
      resource: {
        cluster_id: "cluster-a",
        kind: "NodeGPUResource",
        name: "worker-01",
        node_uid: "node-uid-01",
        resource_version: "42",
      },
      reported_quantity: {
        resource_name: "nvidia.com/gpu",
        capacity: "8",
        allocatable: "8",
      },
    });
    expect(deriveDisplayStatus(gpu, now)).toBe("UNKNOWN");
  });

  it("preserves an explicitly reported zero quantity", () => {
    expect(deriveQuantityState({
      resource_name: "nvidia.com/gpu",
      capacity: "000",
      allocatable: "0",
    })).toMatchObject({ kind: "VALID", capacity: "000", allocatable: "0" });
  });

  it("marks allocatable greater than capacity as a conflict, not free capacity", () => {
    expect(deriveQuantityState({
      resource_name: "nvidia.com/gpu",
      capacity: "2",
      allocatable: "3",
    })).toMatchObject({
      kind: "CONFLICT", reason: "ALLOCATABLE_EXCEEDS_CAPACITY", capacity: "2", allocatable: "3",
    });
  });

  it.each([
    { capacity: 8 },
    { allocatable: ["8"] },
    { resource_name: ["nvidia.com/gpu"] },
    { resource_name: { unexpected: true } },
    { capacity: null },
    { allocatable: 0 },
    { capacity: "1.0" },
  ])("does not coerce malformed quantity evidence into valid counters: %j", (overrides) => {
    const result = deriveQuantityState({
      resource_name: "nvidia.com/gpu",
      capacity: "8",
      allocatable: "8",
      ...overrides,
    });
    expect(result.kind).toBe("UNVERIFIED");
  });

  it.each(["", "not-a-time", null, 0])("rejects invalid snapshot generation metadata: %j", (generated_at) => {
    expect(() => validateSnapshot({ ...snapshot([]), generated_at })).toThrow("invalid observation snapshot");
  });

  it.each([
    { name: " " },
    { cluster_id: " " },
    { namespace: 1 },
    { uid: { unexpected: true } },
    { node_uid: [] },
    { resource_version: 42 },
  ])("rejects invalid resource identity or evidence fields: %j", (overrides) => {
    const record = item();
    expect(() => validateSnapshot({
      ...snapshot([]),
      items: [{ ...record, resource: { ...record.resource, ...overrides } }],
    })).toThrow("invalid observation item");
  });

  it("preserves exact large integer counters", () => {
    expect(deriveQuantityState({
      resource_name: "nvidia.com/gpu",
      capacity: "9007199254740992",
      allocatable: "9007199254740993",
    })).toMatchObject({
      kind: "CONFLICT",
      capacity: "9007199254740992",
      allocatable: "9007199254740993",
    });
  });

  it("uses distinct row keys even when scope identifiers contain separators", () => {
    const first = item({ project_id: "a/b", resource: { ...item().resource, cluster_id: "c" } });
    const second = item({ project_id: "a", resource: { ...item().resource, cluster_id: "b/c" } });
    expect(logicalKey(first)).not.toBe(logicalKey(second));
    expect(validateSnapshot(snapshot([first, second])).items).toHaveLength(2);
  });

  it("rejects duplicate logical resources instead of silently choosing one", () => {
    const duplicate = item();
    expect(() => validateSnapshot(snapshot([duplicate, { ...duplicate, resource: { ...duplicate.resource, resource_version: "43" } }]))).toThrow(ObservationConflictError);
  });
});

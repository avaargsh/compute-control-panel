import { describe, expect, it } from "vitest";
import {
  deriveDisplayStatus,
  deriveFreshness,
  deriveQuantityState,
  formatQuantity,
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
    expect(formatQuantity("0")).toBe("0");
    expect(formatQuantity("000")).toBe("000");
    expect(deriveQuantityState({
      resource_name: "nvidia.com/gpu",
      capacity: "0",
      allocatable: "0",
    }).kind).toBe("VALID");
  });

  it("marks allocatable greater than capacity as a conflict, not free capacity", () => {
    expect(deriveQuantityState({
      resource_name: "nvidia.com/gpu",
      capacity: "2",
      allocatable: "3",
    })).toMatchObject({ kind: "CONFLICT", reason: "ALLOCATABLE_EXCEEDS_CAPACITY" });
  });

  it("rejects duplicate logical resources instead of silently choosing one", () => {
    const duplicate = item();
    expect(() => validateSnapshot(snapshot([duplicate, { ...duplicate, resource: { ...duplicate.resource, resource_version: "43" } }]))).toThrow(ObservationConflictError);
  });
});


describe("observation wire boundary", () => {
  it.each([
    { namespace: 1 },
    { uid: { invalid: "uid" } },
    { node_uid: [] },
    { resource_version: null },
  ])("rejects non-string optional resource identity %o", (fields) => {
    const value = item();
    expect(() => validateSnapshot({
      ...snapshot([]),
      items: [{ ...value, resource: { ...value.resource, ...fields } }],
    })).toThrow("invalid observation item");
  });

  it.each([
    [null],
    [[]],
    [{ resource_name: { invalid: "resource" }, capacity: "8", allocatable: "7" }],
    [{ resource_name: "nvidia.com/gpu", capacity: 8, allocatable: 7 }],
    [{ resource_name: "nvidia.com/gpu", capacity: "8" }],
  ])("rejects malformed quantity wire shape %o", (reported_quantity) => {
    expect(() => validateSnapshot({
      ...snapshot([]),
      items: [{ ...item(), reported_quantity }],
    })).toThrow("invalid observation item");
  });

  it("preserves string-based unverified quantities and optional evidence", () => {
    const quantity = { resource_name: "nvidia.com/gpu", capacity: "", allocatable: "0" };
    const value = item({ reported_quantity: quantity });
    expect(validateSnapshot(snapshot([value]))).toEqual(snapshot([value]));
    expect(deriveQuantityState(quantity).kind).toBe("UNVERIFIED");
    expect(validateSnapshot(snapshot([item()]))).toEqual(snapshot([item()]));
  });

  it("does not coerce non-string quantity values into valid reported counts", () => {
    const malformed = {
      resource_name: "nvidia.com/gpu", capacity: 8, allocatable: 7,
    } as unknown as NonNullable<ObservationItem["reported_quantity"]>;
    expect(deriveQuantityState(malformed).kind).toBe("UNVERIFIED");
  });
});

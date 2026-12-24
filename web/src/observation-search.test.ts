import { describe, expect, it } from "vitest";
import { filterObservationItems } from "./observation-search";

const a = Object.freeze({ resource: Object.freeze({ kind: "Node" as const, name: "worker-A", cluster_id: "east" }), status: "STALE" });
const b = Object.freeze({ resource: Object.freeze({ kind: "NodeGPUResource" as const, name: "worker-B", cluster_id: "west" }), reported_quantity: Object.freeze({ resource_name: "nvidia.com/gpu", capacity: "0", allocatable: "0" }), status: "UNKNOWN" });
const rows = Object.freeze([a, b]);

describe("verified snapshot text search", () => {
  it("preserves the original rows and order for a blank query", () => {
    expect(filterObservationItems(rows, "  ")).toBe(rows);
  });
  it("matches trimmed case-insensitive node, cluster and resource names", () => {
    expect(filterObservationItems(rows, " WORKER-a ")).toEqual([a]);
    expect(filterObservationItems(rows, "WEST")).toEqual([b]);
    expect(filterObservationItems(rows, " NVIDIA.COM/GPU ")).toEqual([b]);
  });
  it("does not mutate rows, quantities or status", () => {
    expect(filterObservationItems(rows, "missing")).toEqual([]);
    expect(filterObservationItems(rows, "worker-b")[0]).toBe(b);
    expect(b.reported_quantity.capacity).toBe("0");
    expect(a.status).toBe("STALE");
    expect(rows).toEqual([a, b]);
  });
  it("returns a row only once when multiple fields match", () => {
    const row = { resource: { kind: "NodeGPUResource" as const, name: "gpu", cluster_id: "gpu" }, reported_quantity: { resource_name: "gpu", capacity: "0", allocatable: "0" } };
    expect(filterObservationItems([row], "GPU")).toEqual([row]);
  });
});

it("matches reported Node and owning Node UIDs without inventing absent identifiers", () => {
  const node = { ...a, resource: { ...a.resource, uid: "NODE-UID-A" } };
  const gpu = { ...b, resource: { ...b.resource, node_uid: "NODE-UID-B" } };
  expect(filterObservationItems([node, gpu], " uid-a ")).toEqual([node]);
  expect(filterObservationItems([node, gpu], " UID-B ")).toEqual([gpu]);
  expect(filterObservationItems(rows, "undefined")).toEqual([]);
});

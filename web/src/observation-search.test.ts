import { describe, expect, it } from "vitest";
import { emptyObservationFilters, filterObservationItems, filterObservationRows, observationFacetOptions, type ObservationFilters } from "./observation-search";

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

describe("verified snapshot facets", () => {
  const select = (filters: Partial<ObservationFilters>) =>
    filterObservationRows(rows, { ...emptyObservationFilters, ...filters }, item => item === a ? "STALE" : "UNKNOWN");

  it("keeps original rows and order when no facets or query are set", () => {
    expect(select({})).toBe(rows);
  });
  it("matches exact cluster and GPU resource identifiers", () => {
    expect(select({ cluster: "west", resourceName: "nvidia.com/gpu" })).toEqual([b]);
    expect(select({ cluster: "WEST" })).toEqual([]);
  });
  it("uses the supplied display status instead of assuming raw status is current", () => {
    expect(filterObservationRows(rows, { ...emptyObservationFilters, status: "AVAILABLE" }, () => "STALE")).toEqual([]);
    expect(select({ status: "STALE" })).toEqual([a]);
  });
  it("combines text search and all facets without widening scope", () => {
    expect(select({ query: " WORKER-B ", cluster: "west", status: "UNKNOWN", resourceName: "nvidia.com/gpu" })).toEqual([b]);
    expect(select({ query: "worker-b", cluster: "east" })).toEqual([]);
  });
  it("preserves row identity, order, and explicit zero", () => {
    expect(select({ status: "UNKNOWN" })[0]).toBe(b);
    expect(b.reported_quantity.capacity).toBe("0");
    expect(rows).toEqual([a, b]);
  });
});

describe("facet options after snapshot refresh", () => {
  it("sorts distinct current identifiers and excludes empty identifiers", () => {
    expect(observationFacetOptions(Object.freeze(["west", "east", "west", ""]), "")).toEqual([
      { value: "east", missing: false }, { value: "west", missing: false },
    ]);
  });
  it("retains a selected missing identifier without widening the filter", () => {
    expect(observationFacetOptions(["west"], "east")).toEqual([
      { value: "east", missing: true }, { value: "west", missing: false },
    ]);
    expect(filterObservationRows([b], { ...emptyObservationFilters, cluster: "east" }, () => "AVAILABLE")).toEqual([]);
  });
  it("restores the normal option when the identifier returns without mutating input", () => {
    const values = Object.freeze(["west", "east"]);
    expect(observationFacetOptions(values, "east")).toEqual([
      { value: "east", missing: false }, { value: "west", missing: false },
    ]);
    expect(values).toEqual(["west", "east"]);
  });
});

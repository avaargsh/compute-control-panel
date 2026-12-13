import { describe, expect, it } from "vitest";
import { sortObservationRows, pageObservationRows, observationPageSizes, type ObservationSort } from "./observation-page";

const row = (name: string, cluster = "east", project = "demo") => Object.freeze({
  project_id: project, resource: Object.freeze({ name, cluster_id: cluster, kind: "Node" as const }),
});
const a = row("a", "west"), b = row("a", "east"), c = row("z");
const rows = Object.freeze([c, a, b]);

describe("verified observation ordering and paging", () => {
  it("preserves source order", () => expect(sortObservationRows(rows, "source")).toBe(rows));
  it("sorts ascending with identity tie breaks without mutating input", () => {
    expect(sortObservationRows(rows, "node-asc")).toEqual([b, a, c]);
    expect(rows).toEqual([c, a, b]);
  });
  it("sorts descending deterministically across input permutations", () => {
    expect(sortObservationRows(rows, "node-desc")).toEqual([c, a, b]);
    expect(sortObservationRows([a, c, b], "node-desc")).toEqual([c, a, b]);
  });
  it("slices without duplicates or omissions", () => {
    const p1 = pageObservationRows(rows, 1, 2), p2 = pageObservationRows(rows, 2, 2);
    expect([...p1.rows, ...p2.rows]).toEqual(rows);
    expect(p2.pageCount).toBe(2);
  });
  it("clamps the page when results shrink", () => expect(pageObservationRows([b], 9, 25)).toEqual({ rows: [b], page: 1, pageCount: 1 }));
  it("returns one inert page for an empty set", () => expect(pageObservationRows([], 5, 25)).toEqual({ rows: [], page: 1, pageCount: 1 }));
  it("uses bounded defaults for invalid paging inputs", () => expect(pageObservationRows(rows, NaN, 0)).toEqual({ rows, page: 1, pageCount: 1 }));
});

describe("pagination invariants across snapshot sizes", () => {
  const fixtureRow = (i: number) => row("node-" + String(i % 31).padStart(2, "0"), "cluster-" + Math.floor(i / 31));
  const orders: ObservationSort[] = ["source", "node-asc", "node-desc"];
  it("preserves all identities and page bounds across every supported size and order", () => {
    for (const n of [0, 1, 9, 10, 11, 24, 25, 26, 49, 50, 51, 99, 100, 101, 257, 1000]) {
      const snapshot = Object.freeze(Array.from({ length: n }, (_, i) => fixtureRow(i)).reverse());
      for (const size of observationPageSizes) {
        for (const order of orders) {
          const sorted = sortObservationRows(snapshot, order);
          const count = pageObservationRows(sorted, 1, size).pageCount;
          const combined = Array.from({ length: count }, (_, i) => pageObservationRows(sorted, i + 1, size).rows).flat();
          expect(combined).toEqual(sorted);
          expect(new Set(combined).size).toBe(n);
          expect(pageObservationRows(sorted, count + 9, size).page).toBe(count);
          expect(pageObservationRows(sorted, -9, size).page).toBe(1);
          expect(snapshot).toHaveLength(n);
        }
      }
    }
  });
  it("orders repeated names identically across reversed inputs", () => {
    const snapshot = Object.freeze(Array.from({ length: 257 }, (_, i) => fixtureRow(i)));
    for (const order of ["node-asc", "node-desc"] as const) {
      expect(sortObservationRows(snapshot, order)).toEqual(sortObservationRows([...snapshot].reverse(), order));
    }
  });
});

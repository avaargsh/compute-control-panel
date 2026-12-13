import { describe, it } from "node:test";
import assert from "node:assert/strict";
import { paginateObservationItems } from "../src/observation-pagination.ts";

const rows = Object.freeze(Array.from({ length: 27 }, (_, index) => Object.freeze({ id: index, capacity: "0", status: "UNKNOWN" })));

describe("verified observation pagination", () => {
  it("keeps order and identity across pages without mutating evidence", () => {
    const first = paginateObservationItems(rows, 1);
    const last = paginateObservationItems(rows, 2);
    assert.equal(first.pageCount, 2);
    assert.deepEqual(first.rows, rows.slice(0, 25));
    assert.deepEqual(last.rows, rows.slice(25));
    assert.equal(last.rows[0], rows[25]);
    assert.equal(last.rows[0].capacity, "0");
    assert.equal(last.rows[0].status, "UNKNOWN");
  });
  it("clamps the page when a refreshed or filtered snapshot shrinks", () => {
    const result = paginateObservationItems(rows.slice(0, 3), 2);
    assert.equal(result.page, 1);
    assert.equal(result.pageCount, 1);
    assert.equal(result.rows.length, 3);
  });
  it("returns an empty page without inventing records", () => {
    assert.deepEqual(paginateObservationItems([], 9), { page: 1, pageCount: 1, rows: [] });
  });
  it("normalizes invalid and out-of-range page requests", () => {
    for (const value of [NaN, Infinity, -1, 0, 1.5]) {
      assert.equal(paginateObservationItems(rows, value).page, 1);
    }
    assert.equal(paginateObservationItems(rows, 99).page, 2);
  });
});

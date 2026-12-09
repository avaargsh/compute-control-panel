import { expect, it } from "vitest";
import { deriveDisplayStatus, deriveFreshness, nextFreshnessDelay, parseObservationTime, type ObservationItem } from "./observation";

const item: ObservationItem = {
  project_id: "project-a", resource: { cluster_id: "cluster-a", kind: "Node", name: "node-a" },
  status: "AVAILABLE", source: "kubernetes/core/v1/node.status",
  observed_at: "2026-12-04T00:00:00Z", expires_at: "2026-12-04T00:01:00Z",
};
const now = new Date("2026-12-04T00:00:30Z");
it("does not mark incomplete or impossible timestamps current", () => {
  for (const observed_at of ["2026", "2026-12-04", "2026-02-30T00:00:00Z", "2026-12-03T24:00:00Z", "2026-12-04T00:00:00", "2026-12-04T00:00:00Z\n"]) {
    const value = { ...item, observed_at };
    expect(deriveFreshness(value, now)).toBe("UNKNOWN");
    expect(deriveDisplayStatus(value, now)).toBe("UNKNOWN");
  }
});
it("does not expire a valid observation before its nanosecond deadline", () => {
  const value = { ...item, expires_at: "2026-12-04T00:00:30.000000001Z" };
  expect(deriveFreshness(value, now)).toBe("CURRENT");
  expect(deriveFreshness(value, new Date(now.getTime() + 1))).toBe("STALE");
});
it("does not mark a sub-millisecond future observation current", () => {
  const value = { ...item, observed_at: "2026-12-04T00:00:30.000000001Z" };
  expect(deriveFreshness(value, now)).toBe("UNKNOWN");
});
it("keeps offset timestamps and normal expiration semantics", () => {
  expect(deriveFreshness({ ...item, observed_at: "2026-12-04T08:00:00+08:00" }, now)).toBe("CURRENT");
  expect(deriveFreshness(item, new Date(item.expires_at))).toBe("STALE");
});
it("schedules sub-millisecond boundaries at the next whole millisecond", () => {
  const value = { ...item, expires_at: "2026-12-04T00:00:30.000000001Z" };
  expect(nextFreshnessDelay([value], now)).toBe(1);
  expect(nextFreshnessDelay([value], new Date(now.getTime() + 1))).toBe(undefined);
});
it("ignores malformed timestamps and caps long browser timer delays", () => {
  const value = { ...item, observed_at: "2026-12-04", expires_at: "2030-12-04T00:00:00Z" };
  expect(nextFreshnessDelay([value], now)).toBe(2_147_483_647);
  expect(nextFreshnessDelay([item], new Date(NaN))).toBe(undefined);
});

it("treats Go zero time as missing observation evidence, including offset representations", () => {
  for (const observed_at of ["0001-01-01T00:00:00Z", "0001-01-01T01:00:00+01:00", "0001-01-01T00:00:00.000000000Z"]) {
    expect(parseObservationTime(observed_at)).toBe(undefined);
    expect(deriveFreshness({ ...item, observed_at }, now)).toBe("UNKNOWN");
    expect(deriveDisplayStatus({ ...item, observed_at, expires_at: "2026-12-04T00:00:29Z" }, now)).toBe("UNKNOWN");
  }
  expect(deriveFreshness({ ...item, expires_at: "0001-01-01T00:00:00Z" }, now)).toBe("UNKNOWN");
});
it("preserves nonzero instants and does not treat them as the missing-time sentinel", () => {
  expect(parseObservationTime("0001-01-01T00:00:00.000000001Z")?.raw).toBe("0001-01-01T00:00:00.000000001Z");
  expect(parseObservationTime(item.observed_at)?.raw).toBe(item.observed_at);
  expect(deriveFreshness(item, now)).toBe("CURRENT");
});

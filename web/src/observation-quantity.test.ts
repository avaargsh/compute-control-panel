import { expect, it } from "vitest";
import { deriveQuantityState, formatQuantity } from "./observation";

const resource_name = "nvidia.com/gpu";
const max = "18446744073709551615";
const overflow = "18446744073709551616";

it("preserves the exact uint64 maximum and explicit zero", () => {
  expect(formatQuantity(max)).toBe(max);
  expect(deriveQuantityState({ resource_name, capacity: max, allocatable: "0" }).kind).toBe("VALID");
});
it("rejects an out-of-range capacity without hiding a valid allocatable counter", () => {
  expect(formatQuantity(overflow)).toBe("未上报或无效");
  expect(formatQuantity("0")).toBe("0");
  expect(deriveQuantityState({ resource_name, capacity: overflow, allocatable: "0" }).kind).toBe("UNVERIFIED");
});
it("rejects out-of-range allocatable rather than reporting a valid-number conflict", () => {
  expect(deriveQuantityState({ resource_name, capacity: max, allocatable: overflow }).kind).toBe("UNVERIFIED");
});
it("preserves leading zeroes for representable quantities", () => {
  const raw = "000" + max;
  expect(formatQuantity(raw)).toBe(raw);
  expect(deriveQuantityState({ resource_name, capacity: raw, allocatable: max }).kind).toBe("VALID");
});
it("retains exact comparison above the JavaScript safe integer range", () => {
  expect(deriveQuantityState({ resource_name, capacity: "9007199254740992", allocatable: "9007199254740993" }).kind).toBe("CONFLICT");
});
it("rejects oversized decimal quantities before numeric comparison", () => {
  const raw = "9".repeat(1000);
  expect(formatQuantity(raw)).toBe("未上报或无效");
  expect(deriveQuantityState({ resource_name, capacity: raw, allocatable: raw }).kind).toBe("UNVERIFIED");
});

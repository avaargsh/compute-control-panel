import { expect, it } from "vitest";
import { resolveConsoleMode } from "./console-mode";

it.each(["demo", "live"] as const)("preserves explicit mode %s", (mode) => {
  expect(resolveConsoleMode(mode)).toBe(mode);
});
it.each([undefined, "", "LIVE", "preview", " demo", "live ", null, 42])("rejects invalid mode %s without defaulting to Demo", (mode) => {
  expect(resolveConsoleMode(mode)).toBeUndefined();
});

import { expect, it } from "vitest";
import { workloadAccess } from "./workload-access";

it("does not turn Demo observations into Workload records or write permission", () => {
  expect(workloadAccess("demo", false)).toEqual({ reason: "DEMO_UNSUPPORTED", list: false, detail: false, create: false, remove: false });
});

it("does not treat a verified Demo flag as Live authority", () => {
  expect(workloadAccess("demo", true).reason).toBe("DEMO_UNSUPPORTED");
});

it("requires a verified Live session before reporting API availability", () => {
  expect(workloadAccess("live", false)).toEqual({ reason: "SESSION_REQUIRED", list: false, detail: false, create: false, remove: false });
});

it("does not infer Workload authority from a verified observation session", () => {
  expect(workloadAccess("live", true)).toEqual({ reason: "API_UNAVAILABLE", list: false, detail: false, create: false, remove: false });
});

import { describe, expect, it } from "vitest";
import { validateLocalAPITarget } from "./proxyTarget";

describe("Vite development API proxy boundary", () => {
  it("rejects an unsupported runtime mode", () => {
    expect(() => validateLocalAPITarget("staging" as "demo" | "live", "https://127.0.0.1:8443")).toThrow(/CCP_CONSOLE_MODE/);
  });

  it("accepts only the loopback Live HTTPS origin", () => {
    expect(validateLocalAPITarget("live", "https://127.0.0.1:8443")).toBe("https://127.0.0.1:8443");
  });

  it("accepts only the loopback Demo HTTP origin", () => {
    expect(validateLocalAPITarget("demo", "http://127.0.0.1:8081")).toBe("http://127.0.0.1:8081");
  });

  it("rejects a remote API target before any browser credentials can be proxied", () => {
    expect(() => validateLocalAPITarget("live", "https://api.example.com")).toThrow(/127.0.0.1/);
  });

  it("rejects HTTP for Live and HTTPS for Demo", () => {
    expect(() => validateLocalAPITarget("live", "http://127.0.0.1:8443")).toThrow(/HTTPS/);
    expect(() => validateLocalAPITarget("demo", "https://127.0.0.1:8081")).toThrow(/HTTP/);
  });

  it("rejects URL credentials, paths, queries and fragments", () => {
    expect(() => validateLocalAPITarget("live", "https://user:pass@127.0.0.1:8443")).toThrow();
    expect(() => validateLocalAPITarget("live", "https://127.0.0.1:8443/api")).toThrow();
    expect(() => validateLocalAPITarget("live", "https://127.0.0.1:8443/?token=x")).toThrow();
    expect(() => validateLocalAPITarget("live", "https://127.0.0.1:8443/#fragment")).toThrow();
  });
});

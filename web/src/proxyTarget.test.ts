import { describe, expect, it } from "vitest";
import { liveProxyOrigin, validateLocalAPITarget } from "./proxyTarget";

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

describe("Live proxy Origin translation", () => {
  const target = "https://127.0.0.1:8443";
  const headers = { host: "127.0.0.1:5173", origin: "https://127.0.0.1:5173", "sec-fetch-site": "same-origin" };
  it("translates the exact local HTTPS browser origin", () => {
    expect(liveProxyOrigin(headers, target)).toBe(target);
  });
  it("accepts the HTTP/2 authority but rejects conflicting Host and authority", () => {
    expect(liveProxyOrigin({ ...headers, host: undefined, ":authority": headers.host }, target)).toBe(target);
    expect(liveProxyOrigin({ ...headers, ":authority": "127.0.0.1:5174" }, target)).toBe("null");
  });
  it("does not make a missing, null, HTTP, upstream or cross-site origin look trusted", () => {
    for (const origin of [undefined, "null", "http://127.0.0.1:5173", target, "https://evil.example"]) {
      expect(liveProxyOrigin({ ...headers, origin }, target)).toBe("null");
    }
  });
  it("rejects a non-loopback host and non-same-origin fetch metadata", () => {
    expect(liveProxyOrigin({ ...headers, host: "evil.example", origin: "https://evil.example" }, target)).toBe("null");
    for (const site of ["cross-site", "same-site", "none"]) {
      expect(liveProxyOrigin({ ...headers, "sec-fetch-site": site }, target)).toBe("null");
    }
  });
});

export type ConsoleMode = "demo" | "live";

export function validateLocalAPITarget(mode: ConsoleMode, value: string): string {
  if (mode !== "demo" && mode !== "live") {
    throw new Error("CCP_CONSOLE_MODE must be demo or live");
  }

  let target: URL;
  try {
    target = new URL(value);
  } catch {
    throw new Error("CCP_API_TARGET must be an absolute loopback API origin");
  }

  if (target.hostname !== "127.0.0.1" ||
      target.username !== "" ||
      target.password !== "" ||
      target.pathname !== "/" ||
      target.search !== "" ||
      target.hash !== "") {
    throw new Error("CCP_API_TARGET must be a credential-free 127.0.0.1 origin without a path");
  }

  if (mode === "live" && target.protocol !== "https:") {
    throw new Error("Live Console API proxy requires HTTPS");
  }
  if (mode === "demo" && target.protocol !== "http:") {
    throw new Error("Demo Console API proxy requires HTTP");
  }

  return target.origin;
}

// A development proxy may translate a genuinely same-origin browser request,
// but must never repair an untrusted or missing Origin into an allowed one.
export function liveProxyOrigin(
  headers: Record<string, string | string[] | undefined>,
  target: string,
): string {
  const { host: http1Host, ":authority": http2Authority, origin, "sec-fetch-site": site } = headers;
  if (http1Host !== undefined && http2Authority !== undefined && http1Host !== http2Authority) return "null";
  const host = http1Host ?? http2Authority;
  if (typeof host !== "string" || !/^127\.0\.0\.1(?::[0-9]{1,5})?$/.test(host) ||
      origin !== "https://" + host ||
      (site !== undefined && site !== "same-origin")) return "null";
  return target;
}

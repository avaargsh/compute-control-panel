import { afterEach, describe, expect, it, vi } from "vitest";
import {
  fetchDemoSnapshot,
  fetchLiveSnapshot,
  loginConsole,
  logoutConsole,
  type FetchLike,
} from "./api";

function response(body: unknown, status = 200): Response {
  return {
    ok: status >= 200 && status < 300,
    status,
    json: async () => body,
  } as Response;
}

const session = {
  authenticated: true,
  project_id: "project-a",
  csrf_token: "csrf-token-a",
};

afterEach(() => {
  vi.unstubAllGlobals();
});

const liveSnapshot = {
  data_mode: "live",
  generated_at: "2026-12-04T00:00:00.000Z",
  items: [{
    project_id: "project-a",
    resource: { cluster_id: "cluster-a", kind: "Node", name: "worker-01", uid: "node-uid-01", resource_version: "42" },
    status: "AVAILABLE",
    source: "kubernetes/core/v1/node.status",
    observed_at: "2026-12-03T23:59:00.000Z",
    expires_at: "2026-12-04T00:01:00.000Z",
  }],
};

describe("Console API boundary", () => {
  it("fences a Live observation read with the same authenticated session and project", async () => {
    const digest = vi.fn(async (_algorithm: AlgorithmIdentifier, _data: BufferSource) => new Uint8Array(32).buffer);
    vi.stubGlobal("crypto", { subtle: { digest } });
    const fetcher = vi.fn<FetchLike>()
      .mockResolvedValueOnce(response(session))
      .mockResolvedValueOnce(response(liveSnapshot))
      .mockResolvedValueOnce(response(session));

    const result = await fetchLiveSnapshot(fetcher);

    expect(result.snapshot.data_mode).toBe("live");
    expect(result.session.project_id).toBe("project-a");
    expect(result.session.marker).toBe("00".repeat(32));
    expect(result.session).not.toHaveProperty("csrf_token");
    expect(digest).toHaveBeenCalledTimes(1);
    expect(digest.mock.calls[0][0]).toBe("SHA-256");
    expect(Array.from(digest.mock.calls[0][1] as Uint8Array)).toEqual(
      Array.from(new TextEncoder().encode(JSON.stringify(["project-a", "csrf-token-a"]))),
    );
    expect(fetcher).toHaveBeenCalledTimes(3);
    for (const [path, options] of fetcher.mock.calls) {
      expect(path).toMatch(/^\/api\/v1\//);
      expect(options?.credentials).toBe("same-origin");
      expect(options?.cache).toBe("no-store");
      expect(options?.redirect).toBe("error");
    }
  });

  it.each([null, [], "authenticated", 1, { authenticated: true }].map((body) => [body]))(
    "rejects malformed session bodies without reading observations or logging out: %j",
    async (body) => {
      const fetcher = vi.fn<FetchLike>().mockResolvedValue(response(body));
      await expect(fetchLiveSnapshot(fetcher)).rejects.toMatchObject({ code: "SESSION_UNVERIFIED" });
      await expect(logoutConsole(fetcher)).rejects.toMatchObject({ code: "SESSION_UNVERIFIED" });
      expect(fetcher.mock.calls.map(([path]) => path)).toEqual([
        "/api/v1/console/session",
        "/api/v1/console/session",
      ]);
    },
  );

  it("rejects a malformed second session fence without returning Live data", async () => {
    const fetcher = vi.fn<FetchLike>()
      .mockResolvedValueOnce(response(session))
      .mockResolvedValueOnce(response(liveSnapshot))
      .mockResolvedValueOnce(response(null));
    await expect(fetchLiveSnapshot(fetcher)).rejects.toMatchObject({ code: "SESSION_UNVERIFIED" });
  });

  it.each([null, [], "authenticated", 1, {}].map((body) => [body]))("rejects unverified login bodies: %j", async (body) => {
    const fetcher = vi.fn<FetchLike>().mockResolvedValueOnce(response(body));
    await expect(loginConsole("admin", "fixture", fetcher)).rejects.toMatchObject({ code: "LOGIN_UNVERIFIED" });
  });

  it("withdraws the read if the session or project changes during the request", async () => {
    const changed = { ...session, csrf_token: "csrf-token-b" };
    const fetcher = vi.fn<FetchLike>()
      .mockResolvedValueOnce(response(session))
      .mockResolvedValueOnce(response(liveSnapshot))
      .mockResolvedValueOnce(response(changed));

    await expect(fetchLiveSnapshot(fetcher)).rejects.toMatchObject({ code: "SESSION_CHANGED" });
  });

  it("rejects a Live payload containing a Demo source", async () => {
    const mixed = {
      ...liveSnapshot,
      items: [{ ...liveSnapshot.items[0], source: "synthetic/demo" }],
    };
    const fetcher = vi.fn<FetchLike>()
      .mockResolvedValueOnce(response(session))
      .mockResolvedValueOnce(response(mixed))
      .mockResolvedValueOnce(response(session));

    await expect(fetchLiveSnapshot(fetcher)).rejects.toMatchObject({ code: "OBSERVATION_INVALID" });
  });

  it("requires the synthetic provenance marker for Demo observations", async () => {
    const demo = {
      data_mode: "demo",
      generated_at: "2026-12-04T00:00:00.000Z",
      items: [{ ...liveSnapshot.items[0], source: "kubernetes/core/v1/node.status" }],
    };
    const fetcher = vi.fn<FetchLike>().mockResolvedValueOnce(response(demo));

    await expect(fetchDemoSnapshot(fetcher)).rejects.toMatchObject({ code: "OBSERVATION_INVALID" });
  });

  it("sends login credentials only to the same-origin login endpoint", async () => {
    const fetcher = vi.fn<FetchLike>().mockResolvedValueOnce(response({ authenticated: true }));

    await loginConsole("admin", "correct-horse", fetcher);

    expect(fetcher).toHaveBeenCalledTimes(1);
    expect(fetcher.mock.calls[0][0]).toBe("/api/v1/console/login");
    expect(fetcher.mock.calls[0][1]).toMatchObject({
      method: "POST",
      credentials: "same-origin",
      cache: "no-store",
      redirect: "error",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ username: "admin", password: "correct-horse" }),
    });
  });

  it("uses the server-issued CSRF token for logout and expects revocation", async () => {
    const fetcher = vi.fn<FetchLike>()
      .mockResolvedValueOnce(response(session))
      .mockResolvedValueOnce(response(null, 204));

    await logoutConsole(fetcher);

    expect(fetcher).toHaveBeenCalledTimes(2);
    expect(fetcher.mock.calls[1][0]).toBe("/api/v1/console/logout");
    expect(fetcher.mock.calls[1][1]).toMatchObject({
      method: "POST",
      credentials: "same-origin",
      headers: { "X-CCP-CSRF": "csrf-token-a" },
    });
  });
});

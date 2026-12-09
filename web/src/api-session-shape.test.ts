import { expect, it } from "vitest";
import { fetchLiveSnapshot, loginConsole, logoutConsole, type FetchLike } from "./api";

const session = { authenticated: true, project_id: "project-a", csrf_token: "fixture-token" };
const snapshot = { data_mode: "live", generated_at: "2026-12-04T00:00:00Z", items: [] };
const malformed = [null, [], "authenticated", 42, true, {}];

function replies(...bodies: unknown[]) {
  const paths: string[] = [];
  const fetcher: FetchLike = async (path) => {
    paths.push(String(path));
    if (paths.length > bodies.length) throw new Error("unexpected request");
    return Response.json(bodies[paths.length - 1]);
  };
  return { paths, fetcher };
}

for (const body of malformed) {
  it(`rejects malformed initial session ${JSON.stringify(body)} without reading observations`, async () => {
    const { paths, fetcher } = replies(body);
    await expect(fetchLiveSnapshot(fetcher)).rejects.toMatchObject({ code: "SESSION_UNVERIFIED" });
    expect(paths).toEqual(["/api/v1/console/session"]);
  });
  it(`rejects malformed final session ${JSON.stringify(body)} without returning a snapshot`, async () => {
    const { fetcher } = replies(session, snapshot, body);
    await expect(fetchLiveSnapshot(fetcher)).rejects.toMatchObject({ code: "SESSION_UNVERIFIED" });
  });
  it(`rejects malformed login ${JSON.stringify(body)} with a typed diagnostic`, async () => {
    const { fetcher } = replies(body);
    await expect(loginConsole("fixture-user", "fixture-password", fetcher)).rejects.toMatchObject({ code: "LOGIN_UNVERIFIED" });
  });
}

it("does not submit logout when its session response is null", async () => {
  const { paths, fetcher } = replies(null);
  await expect(logoutConsole(fetcher)).rejects.toMatchObject({ code: "SESSION_UNVERIFIED" });
  expect(paths).toEqual(["/api/v1/console/session"]);
});

it("preserves successful session bracketing and login", async () => {
  const { fetcher } = replies(session, snapshot, session);
  const result = await fetchLiveSnapshot(fetcher);
  expect(result.snapshot).toEqual(snapshot);
  expect(result.session.project_id).toBe(session.project_id);
  await loginConsole("fixture-user", "fixture-password", replies({ authenticated: true }).fetcher);
});

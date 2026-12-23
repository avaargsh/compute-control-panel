import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { fetchGPUReferences, type FetchLike } from "./api";

const session = { authenticated: true, project_id: "project-a", csrf_token: "fixture-token" };
const expected = { project_id: "project-a", marker: "00".repeat(32) };
const matched = { state: "MATCHED_REFERENCES", counts: { same_resource_plugin_references: 0, namespace_claim_references: 1 } };
function response(body: unknown, status = 200): Response {
  return { ok: status >= 200 && status < 300, status, json: async () => body } as Response;
}
beforeEach(() => vi.stubGlobal("crypto", { subtle: { digest: async () => new Uint8Array(32).buffer } }));
afterEach(() => vi.unstubAllGlobals());
it("reads only the fixed endpoint under the expected same session", async () => {
  const fetcher = vi.fn<FetchLike>().mockResolvedValueOnce(response(session)).mockResolvedValueOnce(response(matched)).mockResolvedValueOnce(response(session));
  expect(await fetchGPUReferences(expected, fetcher)).toEqual(matched);
  expect(fetcher.mock.calls.map(([path]) => path)).toEqual(["/api/v1/console/session", "/api/v1/gpu-references", "/api/v1/console/session"]);
  for (const [, options] of fetcher.mock.calls) expect(options).toMatchObject({ method: "GET", credentials: "same-origin", cache: "no-store", redirect: "error" });
});
it("does not read references if the active session marker or project changed", async () => {
  for (const scope of [{ ...expected, marker: "different" }, { ...expected, project_id: "other" }]) {
    const fetcher = vi.fn<FetchLike>().mockResolvedValueOnce(response(session));
    await expect(fetchGPUReferences(scope, fetcher)).rejects.toMatchObject({ code: "SESSION_CHANGED" });
    expect(fetcher).toHaveBeenCalledTimes(1);
  }
});
it("rejects a changed session after reading positive references", async () => {
  const fetcher = vi.fn<FetchLike>().mockResolvedValueOnce(response(session)).mockResolvedValueOnce(response(matched)).mockResolvedValueOnce(response({ ...session, csrf_token: "changed" }));
  await expect(fetchGPUReferences(expected, fetcher)).rejects.toMatchObject({ code: "SESSION_CHANGED" });
});
it("distinguishes disabled endpoint from unknown evidence and never converts failures to zero", async () => {
  const missing = vi.fn<FetchLike>().mockResolvedValueOnce(response(session)).mockResolvedValueOnce(response({}, 404)).mockResolvedValueOnce(response(session));
  expect(await fetchGPUReferences(expected, missing)).toEqual({ state: "NOT_ENABLED" });
  for (const [status, code] of [[401, "UNAUTHENTICATED"], [403, "FORBIDDEN"], [502, "HTTP_ERROR"]] as const) {
    const fetcher = vi.fn<FetchLike>().mockResolvedValueOnce(response(session)).mockResolvedValueOnce(response({}, status));
    await expect(fetchGPUReferences(expected, fetcher)).rejects.toMatchObject({ code });
  }
  const invalid = vi.fn<FetchLike>().mockResolvedValueOnce(response(session)).mockResolvedValueOnce(response({ ...matched, uuid: "invalid" })).mockResolvedValueOnce(response(session));
  await expect(fetchGPUReferences(expected, invalid)).rejects.toMatchObject({ code: "GPU_REFERENCE_INVALID" });
});

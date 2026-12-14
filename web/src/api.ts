import { readHostInventory } from "./host-inventory-read";
import { parseGPUReference, type GPUReferenceSummary } from "./gpu-reference";
import {
  ObservationConflictError,
  validateSnapshot,
  type ObservationSnapshot,
} from "./observation";

export interface ConsoleSession {
  authenticated: true;
  project_id: string;
  csrf_token: string;
}

export interface LiveSnapshotResult {
  snapshot: ObservationSnapshot;
  // A one-way in-memory marker only. The raw CSRF token never enters query data.
  session: { project_id: string; marker: string };
}

export type FetchLike = (
  input: RequestInfo | URL,
  init?: RequestInit,
) => Promise<Response>;

export class ConsoleAPIError extends Error {
  readonly code: string;
  readonly status?: number;

  constructor(code: string, status?: number) {
    super(code);
    this.name = "ConsoleAPIError";
    this.code = code;
    this.status = status;
  }
}

function requestOptions(init: RequestInit = {}): RequestInit {
  const suppliedHeaders = (init.headers ?? {}) as Record<string, string>;
  const options: RequestInit = {
    ...init,
    credentials: "same-origin",
    cache: "no-store",
    redirect: "error",
    headers: {
      Accept: "application/json",
      ...suppliedHeaders,
    },
  };
  if (typeof AbortSignal !== "undefined" && typeof AbortSignal.timeout === "function") {
    options.signal = AbortSignal.timeout(35_000);
  }
  return options;
}

async function request(path: string, init: RequestInit, fetcher: FetchLike): Promise<Response> {
  try {
    return await fetcher(path, requestOptions(init));
  } catch {
    throw new ConsoleAPIError("TRANSPORT_FAILED");
  }
}

function httpError(status: number): ConsoleAPIError {
  if (status === 401) return new ConsoleAPIError("UNAUTHENTICATED", status);
  if (status === 403) return new ConsoleAPIError("FORBIDDEN", status);
  if (status === 429) return new ConsoleAPIError("RATE_LIMITED", status);
  return new ConsoleAPIError("HTTP_ERROR", status);
}

async function responseJSON<T>(response: Response): Promise<T> {
  if (!response.ok) throw httpError(response.status);
  try {
    return await response.json() as T;
  } catch {
    throw new ConsoleAPIError("INVALID_RESPONSE", response.status);
  }
}

function isResponseObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

async function readSession(fetcher: FetchLike): Promise<ConsoleSession> {
  const response = await request("/api/v1/console/session", { method: "GET" }, fetcher);
  const value = await responseJSON<unknown>(response);
  if (!isResponseObject(value) || value.authenticated !== true ||
      typeof value.project_id !== "string" || !value.project_id ||
      value.project_id.trim() !== value.project_id ||
      typeof value.csrf_token !== "string" || !value.csrf_token ||
      value.csrf_token.trim() !== value.csrf_token) {
    throw new ConsoleAPIError("SESSION_UNVERIFIED");
  }
  return { authenticated: true, project_id: value.project_id, csrf_token: value.csrf_token };
}

async function readSnapshot(
  mode: "demo" | "live",
  fetcher: FetchLike,
  projectID?: string,
): Promise<ObservationSnapshot> {
  const response = await request("/api/v1/observations", { method: "GET" }, fetcher);
  const value = await responseJSON<unknown>(response);

  let snapshot: ObservationSnapshot;
  try {
    snapshot = validateSnapshot(value);
  } catch (error) {
    if (error instanceof ObservationConflictError) {
      throw new ConsoleAPIError("OBSERVATION_CONFLICT");
    }
    throw new ConsoleAPIError("OBSERVATION_INVALID");
  }

  const expectedSource = mode === "demo"
    ? "synthetic/demo"
    : "kubernetes/core/v1/node.status";
  if (snapshot.data_mode !== mode ||
      !snapshot.items.every((item) =>
        item.source === expectedSource &&
        (projectID === undefined || item.project_id === projectID))) {
    throw new ConsoleAPIError("OBSERVATION_INVALID");
  }
  return snapshot;
}

export async function fetchDemoSnapshot(fetcher: FetchLike = fetch): Promise<ObservationSnapshot> {
  return readSnapshot("demo", fetcher);
}

async function sessionMarker(session: ConsoleSession): Promise<string> {
  if (typeof globalThis.crypto?.subtle?.digest !== "function") {
    throw new ConsoleAPIError("SESSION_FINGERPRINT_UNAVAILABLE");
  }
  const bytes = new TextEncoder().encode(JSON.stringify([session.project_id, session.csrf_token]));
  const digest = await globalThis.crypto.subtle.digest("SHA-256", bytes);
  return Array.from(new Uint8Array(digest), (byte) => byte.toString(16).padStart(2, "0")).join("");
}

export async function fetchLiveSnapshot(fetcher: FetchLike = fetch): Promise<LiveSnapshotResult> {
  const before = await readSession(fetcher);
  const snapshot = await readSnapshot("live", fetcher, before.project_id);
  const after = await readSession(fetcher);

  if (before.project_id !== after.project_id || before.csrf_token !== after.csrf_token) {
    throw new ConsoleAPIError("SESSION_CHANGED");
  }
  const marker = await sessionMarker(before);
  return { snapshot, session: { project_id: before.project_id, marker } };
}

export async function loginConsole(
  username: string,
  password: string,
  fetcher: FetchLike = fetch,
): Promise<void> {
  const response = await request("/api/v1/console/login", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ username, password }),
  }, fetcher);
  const value = await responseJSON<unknown>(response);
  if (!isResponseObject(value) || value.authenticated !== true) throw new ConsoleAPIError("LOGIN_UNVERIFIED");
}

export async function logoutConsole(fetcher: FetchLike = fetch): Promise<void> {
  const session = await readSession(fetcher);
  const response = await request("/api/v1/console/logout", {
    method: "POST",
    headers: { "X-CCP-CSRF": session.csrf_token },
  }, fetcher);
  if (!response.ok) throw httpError(response.status);
  if (response.status !== 204) throw new ConsoleAPIError("LOGOUT_UNVERIFIED", response.status);
}

// Explicit read only, bound to the currently verified Live snapshot session.
export async function fetchGPUReferences(
  expected: LiveSnapshotResult["session"],
  fetcher: FetchLike = fetch,
): Promise<GPUReferenceSummary | { state: "NOT_ENABLED" }> {
  const before = await readSession(fetcher);
  if (before.project_id !== expected.project_id || await sessionMarker(before) !== expected.marker) {
    throw new ConsoleAPIError("SESSION_CHANGED");
  }
  const response = await request("/api/v1/gpu-references", { method: "GET" }, fetcher);
  const value = response.status === 404 ? undefined : await responseJSON<unknown>(response);
  const after = await readSession(fetcher);
  if (before.project_id !== after.project_id || before.csrf_token !== after.csrf_token) {
    throw new ConsoleAPIError("SESSION_CHANGED");
  }
  if (response.status === 404) return { state: "NOT_ENABLED" };
  try {
    return parseGPUReference(value);
  } catch {
    throw new ConsoleAPIError("GPU_REFERENCE_INVALID");
  }
}

 // Bind the host read to the already verified Live snapshot, not just to
 // whichever session happens to be active when the button is pressed.
export async function fetchHostInventory(
  expected: LiveSnapshotResult["session"],
  signal: AbortSignal,
  fetcher: FetchLike = fetch,
) {
  return readHostInventory(async (path, active) => {
    const timeout = AbortSignal.timeout(35_000);
    const combined = AbortSignal.any([active, timeout]);
    const response = await fetcher(path, {
      ...requestOptions({ method: "GET" }),
      signal: combined,
    });
    const value = await responseJSON<unknown>(response);
    if (path === "/api/v1/console/session") {
      if (!isResponseObject(value) || value.authenticated !== true ||
          typeof value.project_id !== "string" || typeof value.csrf_token !== "string" ||
          !value.csrf_token || value.project_id !== expected.project_id ||
          await sessionMarker({ authenticated: true, project_id: value.project_id, csrf_token: value.csrf_token }) !== expected.marker) {
        throw new ConsoleAPIError("SESSION_CHANGED");
      }
    }
    return value;
  }, signal);
}

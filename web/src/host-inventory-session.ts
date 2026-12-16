const scopeKeys = ['tenant_id', 'project_id', 'pool_id', 'provider_id', 'cluster_scope', 'cluster_uid', 'model_id', 'gpu_id', 'shape_id', 'fabric_id'] as const;
export type HostInventoryScope = Record<typeof scopeKeys[number], string>;
export type HostInventorySession = HostInventoryScope & { marker: string };
type VerifiedSession = { project_id: string; marker: string; host_inventory_scope?: unknown };

function invalid(): never {
  throw new Error('HOST_INVENTORY_SCOPE_UNVERIFIED');
}

function parseScope(value: unknown, project: string): HostInventoryScope {
  if (typeof value !== 'object' || value === null || Array.isArray(value) ||
      Object.keys(value).length !== scopeKeys.length) invalid();
  const raw = value as Record<string, unknown>;
  const scope = {} as HostInventoryScope;
  for (const key of scopeKeys) {
    const field = raw[key];
    if (!Object.hasOwn(raw, key) || typeof field !== 'string' || !field || field.trim() !== field ||
        /[\u0000-\u001f\u007f-\u009f]/.test(field) || new TextEncoder().encode(field).length > 1024) invalid();
    scope[key] = field;
  }
  if (scope.project_id !== project) invalid();
  return scope;
}

// Inputs must come from independently verified same-origin Session reads.
// This is a display binding, not a user grant or service authorization. Never
// derive scope from evidence rows, browser selection or a service response.
export function bindHostInventorySession(before: VerifiedSession, after: VerifiedSession,
  expected: Pick<VerifiedSession, 'project_id' | 'marker'>): HostInventorySession | undefined {
  if (!expected.project_id || !/^[a-f0-9]{64}$/.test(expected.marker) ||
      before.project_id !== expected.project_id || after.project_id !== expected.project_id ||
      before.marker !== expected.marker || after.marker !== expected.marker) invalid();
  if (before.host_inventory_scope === undefined && after.host_inventory_scope === undefined) return undefined;
  const first = parseScope(before.host_inventory_scope, expected.project_id);
  const last = parseScope(after.host_inventory_scope, expected.project_id);
  if (!scopeKeys.every(key => first[key] === last[key])) invalid();
  return { ...first, marker: expected.marker };
}

export type ScopedHostInventory = { state: 'NOT_ENABLED' } |
  { state: 'SCOPED'; session: HostInventorySession; payload: unknown };

// Only bracket an authorized evidence request; SCOPED does not mean the
// payload is verified or fresh. The caller must still validate it and manage
// the lifetime of displayed evidence. Never cache a pending or failed read.
export async function readScopedHostInventory(
  expected: Pick<VerifiedSession, 'project_id' | 'marker'>,
  readSession: () => Promise<VerifiedSession>,
  readEvidence: () => Promise<unknown>,
  signal?: AbortSignal,
): Promise<ScopedHostInventory> {
  signal?.throwIfAborted();
  const before = await readSession();
  signal?.throwIfAborted();
  const initial = bindHostInventorySession(before, before, expected);
  const payload = initial ? await readEvidence() : undefined;
  signal?.throwIfAborted();
  const after = await readSession();
  signal?.throwIfAborted();
  const session = bindHostInventorySession(before, after, expected);
  if (!session) return { state: 'NOT_ENABLED' };
  return { state: 'SCOPED', session, payload };
}

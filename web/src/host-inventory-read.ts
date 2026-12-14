import type { HostInventoryViewInput } from './host-inventory-view.ts';

type Scope = NonNullable<HostInventoryViewInput['session']>;
const keys = ['tenant_id', 'project_id', 'pool_id', 'provider_id', 'cluster_scope', 'cluster_uid', 'model_id', 'gpu_id', 'shape_id', 'fabric_id', 'marker'] as const;
type Read = (path: string, signal: AbortSignal) => Promise<unknown>;

function record(value: unknown): Record<string, unknown> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error('Invalid session');
  return value as Record<string, unknown>;
}

function sessionScope(value: unknown): Scope {
  const session = record(value);
  const scope = record(session.host_inventory);
  if (session.authenticated !== true || session.project_id !== scope.project_id) throw new Error('Invalid session');
  const result = {} as Scope;
  for (const key of keys) {
    const field = scope[key];
    if (typeof field !== 'string' || !field || field.trim() !== field) throw new Error('Invalid scope');
    result[key] = field;
  }
  if (!/^[a-f0-9]{64}$/.test(result.marker)) throw new Error('Invalid marker');
  return result;
}

// No evidence is returned unless the same authenticated scope brackets the read.
// The caller must still validate freshness and cancel publication on withdrawal.
export async function readHostInventory(read: Read, signal: AbortSignal): Promise<NonNullable<HostInventoryViewInput['evidence']>> {
  signal.throwIfAborted();
  const before = sessionScope(await read('/api/v1/console/session', signal));
  signal.throwIfAborted();
  const payload = await read('/api/v1/console/host-inventory', signal);
  signal.throwIfAborted();
  const after = sessionScope(await read('/api/v1/console/session', signal));
  signal.throwIfAborted();
  if (!keys.every(key => before[key] === after[key])) throw new Error('Session changed');
  return { session: before, payload };
}

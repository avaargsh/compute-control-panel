import { parseRFC3339Nano } from './timestamp.ts';

export interface HostInventoryEvidence {
  host_id: string;
  provider_id: string;
  cluster_scope: string;
  node_uid: string;
  node_resource_version: string;
  lease_uid: string;
  lease_resource_version: string;
  last_recorded_at: string;
  observed_at: string;
  expires_at: string;
}

export interface HostInventory {
  kind: 'AUTHORIZED_HOST_LIVENESS_EVIDENCE';
  items: HostInventoryEvidence[];
  expires_at: string;
  physical_gpu_verified: false;
}

function invalid(): never {
  throw new Error('HOST_INVENTORY_INVALID');
}

function exactRecord(value: unknown, keys: readonly string[]): Record<string, unknown> {
  if (typeof value !== 'object' || value === null || Array.isArray(value) ||
      Object.keys(value).length !== keys.length || !keys.every(key => Object.hasOwn(value, key))) invalid();
  return value as Record<string, unknown>;
}

function identity(value: unknown, maxBytes: number): string {
  if (typeof value !== 'string' || !value || value.trim() !== value ||
      /[\u0000-\u001f\u007f-\u009f]/.test(value) || new TextEncoder().encode(value).length > maxBytes) invalid();
  return value;
}

function instant(value: unknown) {
  return parseRFC3339Nano(value) ?? invalid();
}

// A display boundary only: callers must independently obtain an authorized
// response and a trusted observation clock. This does not authorize a read,
// mount the service endpoint, verify hardware, or establish capacity.
export function parseHostInventory(value: unknown, now: string): HostInventory {
  const clock = instant(now);
  const response = exactRecord(value, ['kind', 'items', 'expires_at', 'physical_gpu_verified']);
  if (response.kind !== 'AUTHORIZED_HOST_LIVENESS_EVIDENCE' || response.physical_gpu_verified !== false ||
      !Array.isArray(response.items) || response.items.length > 256) invalid();
  const expiry = instant(response.expires_at);
  if (clock.nanos >= expiry.nanos) invalid();
  const ids = new Set<string>(), nodes = new Set<string>();
  const items: HostInventoryEvidence[] = [];
  for (const raw of response.items) {
    const row = exactRecord(raw, ['host_id', 'provider_id', 'cluster_scope', 'node_uid', 'node_resource_version', 'lease_uid', 'lease_resource_version', 'last_recorded_at', 'observed_at', 'expires_at']);
    const recorded = instant(row.last_recorded_at), observed = instant(row.observed_at), expires = instant(row.expires_at);
    if (recorded.nanos > observed.nanos || observed.nanos > clock.nanos || observed.nanos >= expires.nanos || expiry.nanos > expires.nanos) invalid();
    const item: HostInventoryEvidence = {
      host_id: identity(row.host_id, 256), provider_id: identity(row.provider_id, 256), cluster_scope: identity(row.cluster_scope, 1024), node_uid: identity(row.node_uid, 256),
      node_resource_version: identity(row.node_resource_version, 1024), lease_uid: identity(row.lease_uid, 1024), lease_resource_version: identity(row.lease_resource_version, 1024),
      last_recorded_at: recorded.raw, observed_at: observed.raw, expires_at: expires.raw,
    };
    if (ids.has(item.host_id) || nodes.has(item.node_uid) ||
        (items.length > 0 && (item.provider_id !== items[0].provider_id || item.cluster_scope !== items[0].cluster_scope))) invalid();
    ids.add(item.host_id);
    nodes.add(item.node_uid);
    items.push(item);
  }
  return { kind: 'AUTHORIZED_HOST_LIVENESS_EVIDENCE', items, expires_at: expiry.raw, physical_gpu_verified: false };
}

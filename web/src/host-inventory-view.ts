import { parseHostInventory, type HostInventory } from './host-inventory.ts';

type SessionMarker = { tenant_id: string; project_id: string; pool_id: string; provider_id: string; cluster_scope: string; cluster_uid: string; model_id: string; gpu_id: string; shape_id: string; fabric_id: string; marker: string };
const scopeKeys = ['tenant_id', 'project_id', 'pool_id', 'provider_id', 'cluster_scope', 'cluster_uid', 'model_id', 'gpu_id', 'shape_id', 'fabric_id', 'marker'] as const;
export type HostInventoryViewInput = {
  session?: SessionMarker;
  evidence?: { session: SessionMarker; payload: unknown };
  now: string;
};
export type HostInventoryView = { state: 'NOT_VERIFIED' } | { state: 'VERIFIED'; evidence: HostInventory };

// Presentation only. A future authorized transport must bind the evidence to
// its actual session, supply current trusted time, and clear it on withdrawal.
export function deriveHostInventoryView({ session, evidence, now }: HostInventoryViewInput): HostInventoryView {
  if (!session || !evidence?.session || !scopeKeys.every(key =>
      typeof session[key] === 'string' && session[key].trim() === session[key] && session[key].length > 0 &&
      session[key] === evidence.session[key])) {
    return { state: 'NOT_VERIFIED' };
  }
  try {
    const parsed = parseHostInventory(evidence.payload, now);
    if (parsed.items.some(item => item.provider_id !== session.provider_id || item.cluster_scope !== session.cluster_scope)) {
      return { state: 'NOT_VERIFIED' };
    }
    return { state: 'VERIFIED', evidence: parsed };
  } catch {
    return { state: 'NOT_VERIFIED' };
  }
}

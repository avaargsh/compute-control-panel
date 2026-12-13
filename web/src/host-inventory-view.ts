import { parseHostInventory, type HostInventory } from './host-inventory.ts';

type SessionMarker = { project_id: string; marker: string };
export type HostInventoryViewInput = {
  session?: SessionMarker;
  evidence?: { session: SessionMarker; payload: unknown };
  now: string;
};
export type HostInventoryView = { state: 'NOT_VERIFIED' } | { state: 'VERIFIED'; evidence: HostInventory };

// Presentation only. A future authorized transport must bind the evidence to
// its actual session, supply current trusted time, and clear it on withdrawal.
export function deriveHostInventoryView({ session, evidence, now }: HostInventoryViewInput): HostInventoryView {
  if (!session?.project_id || !session.marker || !evidence ||
      session.project_id !== evidence.session.project_id || session.marker !== evidence.session.marker) {
    return { state: 'NOT_VERIFIED' };
  }
  try {
    return { state: 'VERIFIED', evidence: parseHostInventory(evidence.payload, now) };
  } catch {
    return { state: 'NOT_VERIFIED' };
  }
}

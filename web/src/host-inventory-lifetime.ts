import { deriveHostInventoryView, type HostInventoryViewInput } from './host-inventory-view.ts';
import { parseRFC3339Nano } from './timestamp.ts';

// A conservative browser display deadline, not an authorization decision.
// Never round a sub-millisecond expiry upward.
export function hostInventoryDisplayDelay(input: HostInventoryViewInput): number | undefined {
  const view = deriveHostInventoryView(input);
  if (view.state !== 'VERIFIED') return undefined;
  const now = parseRFC3339Nano(input.now);
  const expiry = parseRFC3339Nano(view.evidence.expires_at);
  if (!now || !expiry) return undefined;
  const remaining = (expiry.nanos - now.nanos) / 1_000_000n;
  return Number(remaining > 30_000n ? 30_000n : remaining);
}

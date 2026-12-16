import { parseRFC3339Nano } from './timestamp.ts';

export type HostInventoryClock = { wallMs: number; monotonicMs: number };
const maxDisplayMs = 30_000;

function validClock(clock: HostInventoryClock): boolean {
  return Number.isSafeInteger(clock.wallMs) && clock.wallMs >= 0 &&
    Number.isFinite(clock.monotonicMs) && clock.monotonicMs >= 0 &&
    clock.monotonicMs <= Number.MAX_SAFE_INTEGER;
}

// A conservative local display lease, not an authorization or trusted server
// clock. Start only after validating the scoped response. A caller must
// withdraw on session/navigation changes and recheck before displaying.
export function createHostInventoryExpiry(expiresAt: unknown, start: HostInventoryClock) {
  const parsed = parseRFC3339Nano(expiresAt);
  const deadline = parsed && parsed.nanos >= 0n ? Number(parsed.nanos / 1_000_000n) : NaN;
  const origin = { ...start };
  let last = { ...start };
  const budget = Math.min(maxDisplayMs, deadline - origin.wallMs);
  let withdrawn = !validClock(origin) || !Number.isSafeInteger(deadline) || budget <= 0;
  return {
    remaining(clock: HostInventoryClock): number {
      if (withdrawn || !validClock(clock) || clock.wallMs < last.wallMs ||
          clock.monotonicMs < last.monotonicMs) {
        withdrawn = true;
        return 0;
      }
      last = { ...clock };
      const elapsed = Math.max(clock.wallMs - origin.wallMs,
        Math.ceil(clock.monotonicMs - origin.monotonicMs));
      const remaining = Math.max(0, budget - elapsed);
      if (remaining === 0) withdrawn = true;
      return remaining;
    },
    withdraw(): void { withdrawn = true; },
  };
}

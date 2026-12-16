import test from 'node:test';
import assert from 'node:assert/strict';
import { createHostInventoryExpiry } from '../src/host-inventory-expiry.ts';

const wall = Date.parse('2026-12-14T00:00:00Z');
const sample = (offset = 0, elapsed = offset) => ({ wallMs: wall + offset, monotonicMs: 1000 + elapsed });
const expiry = '2026-12-14T00:00:05Z';

test('withdraws at exact server expiry without extending the lifetime', () => {
  const lease = createHostInventoryExpiry(expiry, sample());
  assert.equal(lease.remaining(sample(4999)), 1);
  assert.equal(lease.remaining(sample(5000)), 0);
  assert.equal(lease.remaining(sample(1000)), 0);
});
test('rounds submillisecond evidence expiry down, never up', () => {
  assert.equal(createHostInventoryExpiry('2026-12-14T00:00:00.001999999Z', sample()).remaining(sample()), 1);
  assert.equal(createHostInventoryExpiry('2026-12-14T00:00:00.000999999Z', sample()).remaining(sample()), 0);
});
test('clips excessively long server expiry to a 30-second local ceiling', () => {
  const lease = createHostInventoryExpiry('2026-12-14T00:05:00Z', sample());
  assert.equal(lease.remaining(sample()), 30000);
  assert.equal(lease.remaining(sample(30000)), 0);
});
test('uses the more conservative of wall and monotonic time', () => {
  assert.equal(createHostInventoryExpiry(expiry, sample()).remaining(sample(1000, 3000)), 2000);
  assert.equal(createHostInventoryExpiry(expiry, sample()).remaining(sample(3000, 1000)), 2000);
});
test('wall clock rollback after a valid observation permanently withdraws', () => {
  const lease = createHostInventoryExpiry(expiry, sample());
  assert.equal(lease.remaining(sample(2000)), 3000);
  assert.equal(lease.remaining(sample(1999, 2100)), 0);
  assert.equal(lease.remaining(sample(2500)), 0);
});
test('monotonic rollback permanently withdraws', () => {
  const lease = createHostInventoryExpiry(expiry, sample());
  lease.remaining(sample(2000));
  assert.equal(lease.remaining(sample(2100, 1999)), 0);
});
test('invalid or already expired input cannot create a usable lease', () => {
  for (const value of ['invalid', '2026-12-14T00:00:00Z', '2026-12-13T23:59:59Z']) {
    assert.equal(createHostInventoryExpiry(value, sample()).remaining(sample()), 0);
  }
  for (const bad of [{ wallMs: NaN, monotonicMs: 0 }, { wallMs: wall, monotonicMs: Infinity }, { wallMs: wall, monotonicMs: -1 }]) {
    assert.equal(createHostInventoryExpiry(expiry, bad).remaining(sample()), 0);
    assert.equal(createHostInventoryExpiry(expiry, sample()).remaining(bad), 0);
  }
});
test('explicit withdrawal is permanent', () => {
  const lease = createHostInventoryExpiry(expiry, sample());
  lease.withdraw();
  assert.equal(lease.remaining(sample()), 0);
});

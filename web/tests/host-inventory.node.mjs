import { test } from 'node:test';
import assert from 'node:assert/strict';
import { parseHostInventory } from '../src/host-inventory.ts';

const now = '2026-12-14T00:00:02Z';
const host = {
  host_id: 'host-a', provider_id: 'provider-a', cluster_scope: 'cluster-a', node_uid: 'node-a',
  node_resource_version: '42', lease_uid: 'lease-a', lease_resource_version: '43',
  last_recorded_at: '2026-12-14T00:00:00Z', observed_at: '2026-12-14T00:00:01Z', expires_at: '2026-12-14T00:00:05Z',
};
const envelope = (items = [host]) => ({ kind: 'AUTHORIZED_HOST_LIVENESS_EVIDENCE', items, expires_at: '2026-12-14T00:00:04Z', physical_gpu_verified: false });
const invalid = value => assert.throws(() => parseHostInventory(value, now), /HOST_INVENTORY_INVALID/);

test('preserves authorized empty and positive evidence without adding device claims', () => {
  assert.deepEqual(parseHostInventory(envelope([]), now), envelope([]));
  const input = envelope();
  const result = parseHostInventory(input, now);
  assert.deepEqual(result, input);
  assert.notEqual(result.items[0], input.items[0]);
});
test('rejects malformed envelope and unexpected authority fields', () => {
  for (const value of [null, [], {}, { ...envelope(), physical_gpu_verified: true }, { ...envelope(), physical_gpu_verified: 0 }, { ...envelope(), kind: 'AVAILABLE' }, { ...envelope(), items: null }, { ...envelope(), grant_id: 'secret' }, { ...envelope(), expires_at: undefined }]) invalid(value);
});
test('rejects malformed rows and sensitive or fabricated device fields', () => {
  for (const row of [null, {}, { ...host, host_id: '' }, { ...host, node_uid: ' node' }, { ...host, lease_uid: 1 }, { ...host, node_resource_version: 'x\n' }, { ...host, host_id: 'a'.repeat(257) }, { ...host, session_id: 'secret' }, { ...host, free_gpu: 8 }, { ...host, provider_id: undefined }]) invalid(envelope([row]));
});
test('rejects duplicate host or node, mixed authority and oversized sets', () => {
  for (const row of [{ ...host, host_id: 'other' }, { ...host, node_uid: 'other' }, { ...host, host_id: 'other', node_uid: 'other', provider_id: 'other' }, { ...host, host_id: 'other', node_uid: 'other', cluster_scope: 'other' }]) invalid(envelope([host, row]));
  invalid(envelope(Array.from({ length: 257 }, (_, i) => ({ ...host, host_id: `h${i}`, node_uid: `n${i}` }))));
});
test('rejects future, inconsistent and expired observations including empty results', () => {
  for (const row of [{ ...host, observed_at: '2026-12-14T00:00:03Z' }, { ...host, last_recorded_at: '2026-12-14T00:00:02Z' }, { ...host, expires_at: '2026-12-14T00:00:03Z' }, { ...host, observed_at: '2026-02-30T00:00:00Z' }]) invalid(envelope([row]));
  invalid({ ...envelope([]), expires_at: now });
  assert.throws(() => parseHostInventory(envelope(), 'invalid'), /HOST_INVENTORY_INVALID/);
});
test('preserves nanosecond precision at the half-open expiry boundary', () => {
  const input = { ...envelope([]), expires_at: '2026-12-14T00:00:02.000000001Z' };
  assert.deepEqual(parseHostInventory(input, now), input);
  assert.throws(() => parseHostInventory(input, input.expires_at), /HOST_INVENTORY_INVALID/);
});

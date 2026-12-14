import { hostInventoryDisplayDelay } from '../src/host-inventory-lifetime.ts';
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { deriveHostInventoryView } from '../src/host-inventory-view.ts';

const current = { tenant_id: 'tenant-a', project_id: 'project-a', pool_id: 'pool-a', provider_id: 'provider-a', cluster_scope: 'cluster-a', cluster_uid: 'cluster-uid-a', model_id: 'model-a', gpu_id: 'gpu-a', shape_id: 'shape-a', fabric_id: 'fabric-a', marker: 'session-a' };
const now = '2026-12-14T00:00:02Z';
const host = {
  host_id: 'host-a', provider_id: 'provider-a', cluster_scope: 'cluster-a', node_uid: 'node-a',
  node_resource_version: '42', lease_uid: 'lease-a', lease_resource_version: '43',
  last_recorded_at: '2026-12-14T00:00:00Z', observed_at: '2026-12-14T00:00:01Z', expires_at: '2026-12-14T00:00:05Z',
};
const payload = { kind: 'AUTHORIZED_HOST_LIVENESS_EVIDENCE', items: [host], expires_at: '2026-12-14T00:00:04Z', physical_gpu_verified: false };
const input = { session: current, evidence: { session: current, payload }, now };

test('only a current session receives verified evidence', () => {
  assert.deepEqual(deriveHostInventoryView(input), { state: 'VERIFIED', evidence: payload });
});
test('no session, pending read or changed session never exposes the old host', () => {
  for (const value of [{ ...input, session: undefined }, { ...input, evidence: undefined }, { ...input, session: { ...current, marker: 'new' } }, { ...input, session: { ...current, project_id: 'other' } }]) {
    assert.deepEqual(deriveHostInventoryView(value), { state: 'NOT_VERIFIED' });
  }
});
test('empty scope is distinct from unavailable or stale evidence', () => {
  const empty = { ...payload, items: [] };
  assert.deepEqual(deriveHostInventoryView({ ...input, evidence: { session: current, payload: empty } }), { state: 'VERIFIED', evidence: empty });
  assert.deepEqual(deriveHostInventoryView({ ...input, now: payload.expires_at }), { state: 'NOT_VERIFIED' });
  assert.deepEqual(deriveHostInventoryView({ ...input, evidence: { session: current, payload: empty }, now: payload.expires_at }), { state: 'NOT_VERIFIED' });
});
test('invalid clock or response never exposes evidence', () => {
  assert.deepEqual(deriveHostInventoryView({ ...input, now: 'invalid' }), { state: 'NOT_VERIFIED' });
  assert.deepEqual(deriveHostInventoryView({ ...input, evidence: { session: current, payload: { ...payload, physical_gpu_verified: true } } }), { state: 'NOT_VERIFIED' });
});

test('withdraws evidence on any request scope change, even for empty results', () => {
  for (const field of ['tenant_id', 'pool_id', 'provider_id', 'cluster_scope']) {
    for (const items of [[host], []]) {
      assert.deepEqual(deriveHostInventoryView({ ...input, session: { ...current, [field]: 'other' }, evidence: { session: current, payload: { ...payload, items } } }), { state: 'NOT_VERIFIED' });
    }
  }
});
test('rejects internally consistent rows from a foreign provider or cluster', () => {
  for (const field of ['provider_id', 'cluster_scope']) {
    assert.deepEqual(deriveHostInventoryView({ ...input, evidence: { session: current, payload: { ...payload, items: [{ ...host, [field]: 'other' }] } } }), { state: 'NOT_VERIFIED' });
  }
});
test('fails closed on missing scope metadata or evidence session', () => {
  for (const field of Object.keys(current)) {
    const incomplete = { ...current, [field]: undefined };
    assert.deepEqual(deriveHostInventoryView({ ...input, session: incomplete, evidence: { session: incomplete, payload } }), { state: 'NOT_VERIFIED' });
  }
  assert.deepEqual(deriveHostInventoryView({ ...input, evidence: { payload } }), { state: 'NOT_VERIFIED' });
});

for (const field of ['cluster_uid', 'model_id', 'gpu_id', 'shape_id', 'fabric_id']) {
  test(`withdraws positive and empty evidence when ${field} changes`, () => {
    for (const items of [[host], []]) {
      const data = { ...payload, items };
      assert.deepEqual(deriveHostInventoryView({ ...input, session: { ...current, [field]: 'other' }, evidence: { session: current, payload: data } }), { state: 'NOT_VERIFIED' });
      const incomplete = { ...current, [field]: undefined };
      assert.deepEqual(deriveHostInventoryView({ ...input, session: incomplete, evidence: { session: incomplete, payload: data } }), { state: 'NOT_VERIFIED' });
    }
  });
}

test('display lifetime is bounded by evidence expiry', () => {
  assert.equal(hostInventoryDisplayDelay(input), 2000);
  assert.equal(hostInventoryDisplayDelay({ ...input, now: payload.expires_at }), undefined);
  assert.equal(hostInventoryDisplayDelay({ ...input, now: '2026-12-14T00:00:03.999999999Z' }), 0);
});
test('display lifetime is capped even for a long-lived empty response', () => {
  assert.equal(hostInventoryDisplayDelay({ ...input, evidence: { session: current, payload: { ...payload, items: [], expires_at: '2026-12-14T00:10:00Z' } } }), 30000);
});
test('invalid or withdrawn evidence cannot acquire a display lifetime', () => {
  assert.equal(hostInventoryDisplayDelay({ ...input, session: undefined }), undefined);
  assert.equal(hostInventoryDisplayDelay({ ...input, now: 'invalid' }), undefined);
  assert.equal(hostInventoryDisplayDelay({ ...input, session: { ...current, marker: 'changed' } }), undefined);
});

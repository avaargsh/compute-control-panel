import { test } from 'node:test';
import assert from 'node:assert/strict';
import { deriveHostInventoryView } from '../src/host-inventory-view.ts';

const current = { project_id: 'project-a', marker: 'session-a' };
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

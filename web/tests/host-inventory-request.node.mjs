import test from 'node:test';
import assert from 'node:assert/strict';
import { readScopedHostInventory } from '../src/host-inventory-session.ts';

const scope = { tenant_id: 'tenant-a', project_id: 'project-a', pool_id: 'pool-a', provider_id: 'provider-a', cluster_scope: 'cluster-a', cluster_uid: 'uid-a', model_id: 'model-a', gpu_id: 'gpu-a', shape_id: 'shape-a', fabric_id: 'fabric-a' };
const expected = { project_id: 'project-a', marker: 'a'.repeat(64) };
const enabled = { ...expected, host_inventory_scope: scope };
const payload = { kind: 'AUTHORIZED_HOST_LIVENESS_EVIDENCE', items: [] };
function fixture(before = enabled, after = enabled, read = async () => payload) {
  const calls = [];
  let count = 0;
  return { calls, run: signal => readScopedHostInventory(expected, async () => {
    calls.push('session');
    return count++ === 0 ? before : after;
  }, async () => { calls.push('evidence'); return read(); }, signal) };
}
test('returns evidence only after matching session and full scope', async () => {
  const f = fixture();
  assert.deepEqual(await f.run(), { state: 'SCOPED', session: { ...scope, marker: expected.marker }, payload });
  assert.deepEqual(f.calls, ['session', 'evidence', 'session']);
});
test('disabled does not request evidence and rechecks session', async () => {
  const f = fixture(expected, expected);
  assert.deepEqual(await f.run(), { state: 'NOT_ENABLED' });
  assert.deepEqual(f.calls, ['session', 'session']);
});
test('rejects invalid initial scope before source read', async () => {
  const f = fixture({ ...enabled, host_inventory_scope: { ...scope, pool_id: '' } });
  await assert.rejects(f.run()); assert.deepEqual(f.calls, ['session']);
});
test('withdraws on every changed scope after source read', async () => {
  for (const key of Object.keys(scope)) {
    const f = fixture(enabled, { ...enabled, host_inventory_scope: { ...scope, [key]: 'changed' } });
    await assert.rejects(f.run()); assert.deepEqual(f.calls, ['session', 'evidence', 'session']);
  }
});
test('withdraws after session replacement or scope removal', async () => {
  for (const after of [expected, { ...enabled, marker: 'b'.repeat(64) }]) await assert.rejects(fixture(enabled, after).run());
  await assert.rejects(fixture(expected, enabled).run());
});
test('source errors never publish an empty success', async () => {
  const f = fixture(enabled, enabled, async () => { throw new Error('forbidden'); });
  await assert.rejects(f.run(), /forbidden/);
});
test('cancellation before request or during source prevents publication', async () => {
  const first = new AbortController(); first.abort();
  const f = fixture(); await assert.rejects(f.run(first.signal)); assert.deepEqual(f.calls, []);
  const second = new AbortController();
  const g = fixture(enabled, enabled, async () => { second.abort(); return payload; });
  await assert.rejects(g.run(second.signal)); assert.deepEqual(g.calls, ['session', 'evidence']);
});
test('cancellation while final session is in flight prevents late result', async () => {
  const controller = new AbortController(); let calls = 0;
  await assert.rejects(readScopedHostInventory(expected, async () => {
    if (++calls === 2) controller.abort(); return enabled;
  }, async () => payload, controller.signal));
  assert.equal(calls, 2);
});

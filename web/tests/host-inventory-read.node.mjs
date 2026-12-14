import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readHostInventory } from '../src/host-inventory-read.ts';

const scope = { tenant_id: 't', project_id: 'p', pool_id: 'pool', provider_id: 'provider', cluster_scope: 'cluster', cluster_uid: 'uid', model_id: 'model', gpu_id: 'gpu', shape_id: 'shape', fabric_id: 'fabric', marker: 'a'.repeat(64) };
const session = { authenticated: true, project_id: 'p', host_inventory: scope };
test('brackets evidence with matching authenticated sessions', async () => {
  const paths = [];
  const result = await readHostInventory(async path => {
    paths.push(path);
    return path.endsWith('/session') ? session : { items: [] };
  }, new AbortController().signal);
  assert.deepEqual(paths, ['/api/v1/console/session', '/api/v1/console/host-inventory', '/api/v1/console/session']);
  assert.deepEqual(result, { session: scope, payload: { items: [] } });
});
test('rejects changed marker, changed scope, missing scope and revoked session', async () => {
  for (const after of [
    { ...session, host_inventory: { ...scope, marker: 'b'.repeat(64) } },
    { ...session, host_inventory: { ...scope, pool_id: 'other' } },
    { authenticated: true, project_id: 'p' },
    { ...session, authenticated: false },
  ]) {
    let n = 0;
    await assert.rejects(readHostInventory(async () => [session, {}, after][n++], new AbortController().signal));
  }
});
test('does not fetch evidence for missing scope or cancelled read', async () => {
  let calls = 0;
  await assert.rejects(readHostInventory(async () => { calls++; return {}; }, new AbortController().signal));
  assert.equal(calls, 1);
  const controller = new AbortController();
  controller.abort();
  await assert.rejects(readHostInventory(async () => { calls++; return session; }, controller.signal));
  assert.equal(calls, 1);
});
test('rejects withdrawal during final session read', async () => {
  const controller = new AbortController();
  let n = 0;
  await assert.rejects(readHostInventory(async () => {
    if (++n === 3) controller.abort();
    return n === 2 ? {} : session;
  }, controller.signal));
});

import test from 'node:test';
import assert from 'node:assert/strict';
import { bindHostInventorySession } from '../src/host-inventory-session.ts';

const scope = Object.freeze({ tenant_id: 'tenant-a', project_id: 'project-a', pool_id: 'pool-a', provider_id: 'provider-a', cluster_scope: 'cluster-a', cluster_uid: 'uid-a', model_id: 'model-a', gpu_id: 'gpu-a', shape_id: 'shape-a', fabric_id: 'fabric-a' });
const expected = { project_id: 'project-a', marker: 'a'.repeat(64) };
const session = (binding = scope) => ({ ...expected, host_inventory_scope: binding });

test('binds complete fixed server scope to verified session', () => {
  assert.deepEqual(bindHostInventorySession(session(), session(), expected), { ...scope, marker: expected.marker });
});
test('disabled scope on both reads is not enabled', () => {
  assert.equal(bindHostInventorySession(expected, expected, expected), undefined);
});
test('withdraws when scope appears or disappears', () => {
  assert.throws(() => bindHostInventorySession(expected, session(), expected));
  assert.throws(() => bindHostInventorySession(session(), expected, expected));
});
test('rejects each changed scope field', () => {
  for (const key of Object.keys(scope)) {
    assert.throws(() => bindHostInventorySession(session(), session({ ...scope, [key]: 'foreign' }), expected), key);
  }
});
test('rejects missing extra empty and unbounded scope fields', () => {
  for (const key of Object.keys(scope)) {
    const partial = { ...scope }; delete partial[key];
    for (const invalid of [partial, { ...scope, [key]: '' }, { ...scope, [key]: ' padded ' }, { ...scope, [key]: 'x'.repeat(1025) }, { ...scope, [key]: 'bad\u0000id' }]) {
      assert.throws(() => bindHostInventorySession(session(invalid), session(invalid), expected), key);
    }
  }
  assert.throws(() => bindHostInventorySession(session({ ...scope, grant_id: 'private' }), session(), expected));
  for (const invalid of [null, [], 1, 'scope']) assert.throws(() => bindHostInventorySession(session(invalid), session(invalid), expected));
});
test('rejects wrong project and changed session fingerprint', () => {
  const foreign = { ...scope, project_id: 'project-b' };
  assert.throws(() => bindHostInventorySession(session(foreign), session(foreign), expected));
  assert.throws(() => bindHostInventorySession(session(), { ...session(), marker: 'b'.repeat(64) }, expected));
  assert.throws(() => bindHostInventorySession(session(), session(), { ...expected, marker: 'b'.repeat(64) }));
});
test('never treats rows or empty evidence as scope metadata', () => {
  for (const payload of [{ kind: 'AUTHORIZED_HOST_LIVENESS_EVIDENCE', items: [], physical_gpu_verified: false }, [{ provider_id: 'provider-a', cluster_scope: 'cluster-a' }]]) {
    assert.throws(() => bindHostInventorySession(session(payload), session(payload), expected));
  }
});

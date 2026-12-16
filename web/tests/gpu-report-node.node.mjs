import { test } from 'node:test';
import assert from 'node:assert/strict';
import * as detail from '../src/node-detail.ts';

const node = Object.freeze({ project_id: 'p', source: 'kubernetes/core/v1/node.status',
  resource: Object.freeze({ kind: 'Node', name: 'worker', cluster_id: 'c', uid: 'uid-a', resource_version: '11' }) });
const gpu = Object.freeze({ ...node,
  resource: Object.freeze({ kind: 'NodeGPUResource', name: 'worker/nvidia.com/gpu', cluster_id: 'c', node_uid: 'uid-a', resource_version: '10' }) });
const patch = (item, fields) => ({ ...item, resource: { ...item.resource, ...fields } });
const missing = { kind: 'UNMATCHED' };

test('unique scoped Node UID matches despite different display name and revision', () => {
  const result = detail.relatedNodeForGPUReport(gpu, [gpu, node]);
  assert.equal(result.kind, 'MATCHED');
  assert.equal(result.node, node);
  assert.deepEqual(detail.relatedGPUReports(node, [gpu]), [gpu]);
});
test('rejects missing UID or source and non-report input', () => {
  for (const item of [patch(gpu, { node_uid: undefined }), { ...gpu, source: '' }, node]) {
    assert.deepEqual(detail.relatedNodeForGPUReport(item, [node]), missing);
  }
});
test('never associates a recreated Node or same-name report without matching UID', () => {
  assert.deepEqual(detail.relatedNodeForGPUReport(gpu, [patch(node, { uid: 'uid-b' })]), missing);
  assert.deepEqual(detail.relatedNodeForGPUReport(patch(gpu, { name: 'worker', node_uid: undefined }), [node]), missing);
});
test('requires exact project, cluster, namespace and source', () => {
  const foreign = [{ ...node, project_id: 'other' }, patch(node, { cluster_id: 'other' }),
    patch(node, { namespace: 'other' }), { ...node, source: 'synthetic/demo' }];
  assert.deepEqual(detail.relatedNodeForGPUReport(gpu, foreign), missing);
  assert.equal(detail.relatedNodeForGPUReport(gpu, [...foreign, node]).node, node);
});
test('rejects ambiguous matching Node identity rather than picking the first', () => {
  const other = patch(node, { name: 'another-worker', resource_version: '12' });
  assert.deepEqual(detail.relatedNodeForGPUReport(gpu, [node, other]), { kind: 'AMBIGUOUS' });
  assert.deepEqual(detail.relatedNodeForGPUReport(gpu, [other, node]), { kind: 'AMBIGUOUS' });
});

test('suppresses forward GPU evidence for every conflicting scoped Node', () => {
  const other = patch(node, { name: 'another-worker', resource_version: '12' });
  for (const items of [[node, other, gpu], [other, gpu, node]]) {
    for (const candidate of [node, other]) {
      assert.deepEqual(detail.relatedGPUReports(candidate, items), []);
      assert.equal(detail.hasAmbiguousNodeIdentity(candidate, items), true);
    }
  }
});
test('does not treat foreign scope or recreated UID as a Node identity conflict', () => {
  const items = [node, gpu, { ...node, project_id: 'other' }, patch(node, { cluster_id: 'other' }),
    patch(node, { namespace: 'other' }), { ...node, source: 'other' }, patch(node, { uid: 'uid-b' })];
  assert.equal(detail.hasAmbiguousNodeIdentity(node, items), false);
  assert.deepEqual(detail.relatedGPUReports(node, items), [gpu]);
});

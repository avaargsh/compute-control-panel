import { test } from 'node:test';
import assert from 'node:assert/strict';
import * as list from '../src/resource-list.ts';

const node = { resource: { name: 'worker-a', cluster_id: 'east', uid: 'NODE-ID-A' }, message: 'secret-diagnostic' };
const gpu = { resource: { name: 'worker-b', cluster_id: 'west', node_uid: 'NODE-ID-B' }, reported_quantity: { resource_name: 'nvidia.com/gpu', capacity: '0', allocatable: '0' } };
const defaults = { query: '', status: 'all', descending: false, page: 1, pageSize: 20 };
const select = (query) => list.selectResourceRows([node, gpu].map(item => ({ item, name: item.resource.name, cluster: item.resource.cluster_id, status: 'UNKNOWN', search: list.observationSearchFields(item) })), { ...defaults, query }).rows.map(row => row.item);
test('matches Node UID and owning Node UID in unified list', () => {
  assert.deepEqual(select(' node-id-a '), [node]);
  assert.deepEqual(select(' NODE-ID-B '), [gpu]);
});
test('preserves GPU resource names and excludes diagnostic or absent fields', () => {
  assert.deepEqual(select('NVIDIA.COM/GPU'), [gpu]);
  assert.deepEqual(select('secret-diagnostic'), []);
  assert.deepEqual(select('undefined'), []);
});

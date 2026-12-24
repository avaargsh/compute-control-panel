import { test } from 'node:test';
import assert from 'node:assert/strict';
import { selectResourceRows } from '../src/resource-list.ts';

const rows = Object.freeze([
  Object.freeze({ name: 'worker-a', cluster: 'east', status: 'AVAILABLE', search: ['nvidia.com/gpu'] }),
  Object.freeze({ name: 'worker-b', cluster: 'east-2', status: 'AVAILABLE', search: ['amd.com/gpu'] }),
  Object.freeze({ name: 'worker-c', cluster: 'east', status: 'STALE', search: ['amd.com/gpu'] }),
  Object.freeze({ name: 'worker-d', cluster: 'all', status: 'UNKNOWN', search: [] }),
]);
const select = (options = {}) => selectResourceRows(rows, { query: '', status: 'all', descending: false, page: 1, pageSize: 20, ...options });
test('matches exact cluster identity, not a prefix or normalized search', () => {
  assert.deepEqual(select({ cluster: 'east' }).rows, [rows[0], rows[2]]);
  assert.equal(select({ cluster: 'EAST' }).total, 0);
});
test('intersects cluster, status and text filters before pagination', () => {
  assert.deepEqual(select({ cluster: 'east', status: 'AVAILABLE', query: 'worker', page: 9, pageSize: 1 }), { rows: [rows[0]], total: 1, page: 1, pageCount: 1 });
});
test('distinguishes the real cluster all from the empty filter', () => {
  assert.deepEqual(select({ cluster: 'all' }).rows, [rows[3]]);
  assert.deepEqual(select({ cluster: '' }).rows, rows);
  assert.deepEqual(select().rows, rows);
});

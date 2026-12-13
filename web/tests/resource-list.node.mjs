import { test } from 'node:test';
import assert from 'node:assert/strict';
import { selectResourceRows } from '../src/resource-list.ts';

const rows = [
  { name: 'worker-b', cluster: 'west', status: 'AVAILABLE', search: ['nvidia.com/gpu'] },
  { name: 'worker-a', cluster: 'east', status: 'STALE', search: ['amd.com/gpu'] },
  { name: 'worker-a', cluster: 'west', status: 'UNKNOWN', search: ['nvidia.com/gpu'] },
];
const defaults = { query: '', status: 'all', descending: false, page: 1, pageSize: 2 };
const select = (options = {}, input = rows) => selectResourceRows(input, { ...defaults, ...options });
test('sorts by name and cluster without mutating input', () => {
  assert.deepEqual(select().rows, [rows[1], rows[2]]);
  assert.equal(rows[0].name, 'worker-b');
});
test('searches name, cluster and visible resource type case insensitively', () => {
  assert.deepEqual(select({ query: '  NVIDIA  ' }).rows, [rows[2], rows[0]]);
  assert.deepEqual(select({ query: 'east' }).rows, [rows[1]]);
});
test('combines search and display status', () => {
  assert.deepEqual(select({ query: 'worker', status: 'STALE' }).rows, [rows[1]]);
});
test('sorts descending and paginates', () => {
  assert.deepEqual(select({ descending: true, page: 2 }).rows, [rows[1]]);
});
test('clamps page after a snapshot shrinks', () => {
  const result = select({ page: 9 }, [rows[0]]);
  assert.equal(result.page, 1);
  assert.equal(result.pageCount, 1);
  assert.equal(result.total, 1);
});
test('distinguishes no matches from a nonempty source', () => {
  assert.deepEqual(select({ query: 'missing', page: 9 }), { rows: [], total: 0, page: 1, pageCount: 1 });
});

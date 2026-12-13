import { test } from 'node:test';
import assert from 'node:assert/strict';
import { selectResourceRows, observationFacetOptions, resourcePageSizes } from '../src/resource-list.ts';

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

const convergenceRow = (name, identity = name) => ({name, identity, cluster: 'c', status: 'AVAILABLE', search: []});
const convergenceOptions = {query: '', status: 'all', descending: false, page: 1, pageSize: 20};
test('missing selected facet remains explicit without widening scope', () => {
  assert.deepEqual(observationFacetOptions(['b', '', 'b'], 'a'), [{value:'a',missing:true},{value:'b',missing:false}]);
  assert.deepEqual(selectResourceRows([convergenceRow('b')], {...convergenceOptions,cluster:'a'}).rows, []);
});
test('source order is preserved when explicitly selected', () => {
  const rows = Object.freeze([convergenceRow('b'), convergenceRow('a')]);
  assert.deepEqual(selectResourceRows(rows,{...convergenceOptions,sourceOrder:true}).rows, rows);
});
test('identity resolves name and cluster ties deterministically', () => {
  const a = convergenceRow('same','a'), b = convergenceRow('same','b');
  assert.deepEqual(selectResourceRows([b,a],convergenceOptions).rows,[a,b]);
});
test('nonfinite pages and page sizes have safe defaults', () => {
  const rows = [convergenceRow('a')];
  assert.deepEqual(selectResourceRows(rows,{...convergenceOptions,page:NaN,pageSize:Infinity}),{rows,total:1,page:1,pageCount:1});
});
test('all supported page sizes preserve all identities at 1000 rows', () => {
  const rows = Object.freeze(Array.from({length:1000},(_,i)=>convergenceRow(String(i).padStart(4,'0'))).reverse());
  for (const size of resourcePageSizes) {
    const first = selectResourceRows(rows,{...convergenceOptions,pageSize:size});
    const all = Array.from({length:first.pageCount},(_,i)=>selectResourceRows(rows,{...convergenceOptions,page:i+1,pageSize:size}).rows).flat();
    assert.equal(new Set(all).size,1000);
    assert.equal(all.length,1000);
    assert.equal(all[0].name,'0000');
  }
});

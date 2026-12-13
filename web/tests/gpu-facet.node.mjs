import { test } from 'node:test';
import assert from 'node:assert/strict';
import { selectResourceRows } from '../src/resource-list.ts';
const rows = Object.freeze([
  Object.freeze({name:'a',cluster:'east',status:'UNKNOWN',resourceName:'nvidia.com/gpu',search:['nvidia.com/gpu'],capacity:'0'}),
  Object.freeze({name:'b',cluster:'east',status:'UNKNOWN',resourceName:'nvidia.com/gpu-shared',search:['nvidia.com/gpu-shared'],capacity:'8'}),
  Object.freeze({name:'c',cluster:'west',status:'STALE',resourceName:'nvidia.com/gpu',search:['nvidia.com/gpu'],capacity:'4'}),
  Object.freeze({name:'d',cluster:'east',status:'UNKNOWN',search:['nvidia.com/gpu'],capacity:'2'}),
]);
const select = (options = {}) => selectResourceRows(rows,{query:'',status:'all',descending:false,page:1,pageSize:20,...options});
test('resource facet matches exact identifier, not search fields or prefixes',()=>{
  assert.deepEqual(select({resourceName:'nvidia.com/gpu'}).rows,[rows[0],rows[2]]);
  assert.equal(select({resourceName:'NVIDIA.COM/GPU'}).total,0);
});
test('intersects resource, cluster, status and query before pagination and preserves zero',()=>{
  const result=select({resourceName:'nvidia.com/gpu',cluster:'east',status:'UNKNOWN',query:'NVIDIA',page:9,pageSize:1});
  assert.deepEqual(result,{rows:[rows[0]],total:1,page:1,pageCount:1});
  assert.equal(result.rows[0].capacity,'0');
});
test('blank resource facet preserves all authorized rows',()=>assert.deepEqual(select({resourceName:''}).rows,rows));

import { test } from 'node:test';
import assert from 'node:assert/strict';
import { relatedGPUReports } from '../src/node-detail.ts';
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

const node = Object.freeze({project_id:'p', source:'kubernetes/core/v1/node.status', resource:Object.freeze({kind:'Node',name:'worker',cluster_id:'c',uid:'u',resource_version:'10'})});
const gpu = Object.freeze({...node,resource:Object.freeze({kind:'NodeGPUResource',name:'worker/nvidia.com/gpu',cluster_id:'c',node_uid:'u',resource_version:'11'}),reported_quantity:Object.freeze({resource_name:'nvidia.com/gpu',capacity:'0',allocatable:'0'})});
const withResource = (item, fields) => ({...item,resource:{...item.resource,...fields}});
test('UID rather than display name; explicit zero and differing revision preserved',()=>{assert.deepEqual(relatedGPUReports(node,[node,gpu,withResource(gpu,{node_uid:'old'})]),[gpu]);assert.equal(relatedGPUReports(node,[gpu])[0],gpu);assert.equal(gpu.reported_quantity.capacity,'0');});
test('project, cluster, namespace, source, kind and absent UID fail closed',()=>{const invalid=[{...gpu,project_id:'other'},withResource(gpu,{cluster_id:'other'}),withResource(gpu,{namespace:'other'}),{...gpu,source:'synthetic/demo'},withResource(gpu,{kind:'Node'}),withResource(gpu,{node_uid:undefined})];assert.deepEqual(relatedGPUReports(node,invalid),[]);assert.deepEqual(relatedGPUReports(withResource(node,{uid:undefined}),[gpu]),[]);assert.deepEqual(relatedGPUReports({...node,source:''},[{...gpu,source:''}]),[]);});
test('node identity replacement removes former GPU association even under same name',()=>{assert.deepEqual(relatedGPUReports(withResource(node,{uid:'new'}),[gpu]),[]);});
test('pagination or exact filter selects nodes only; related report comes from entire verified snapshot',()=>{const nodes=Object.freeze(Array.from({length:103},(_,i)=>Object.freeze({...node,resource:Object.freeze({...node.resource,name:'worker-'+String(i).padStart(3,'0'),uid:'u-'+i})})));const reports=Object.freeze(nodes.map((n,i)=>Object.freeze({...gpu,resource:Object.freeze({...gpu.resource,name:n.resource.name+'/nvidia.com/gpu',node_uid:n.resource.uid,resource_version:String(i+100)})})));const snapshot=Object.freeze([...nodes,...reports]);const rows=nodes.map(n=>({item:n,name:n.resource.name,cluster:n.resource.cluster_id,status:'AVAILABLE',search:[n.resource.uid]}));let all=[];for(let p=1;p<=11;p++){const page=selectResourceRows(rows,{query:'',status:'all',descending:false,page:p,pageSize:10});for(const row of page.rows){const matches=relatedGPUReports(row.item,snapshot);assert.equal(matches.length,1);assert.equal(matches[0].resource.node_uid,row.item.resource.uid);all.push(row.item.resource.uid);}}assert.equal(new Set(all).size,103);assert.equal(all.length,103);});
test('same UID in unrelated scope never appears in paginated detail',()=>{const snapshot=[node,gpu,{...gpu,project_id:'foreign'},withResource(gpu,{cluster_id:'foreign'}),{...gpu,source:'foreign'}];const selected=selectResourceRows([{item:node,name:'worker',cluster:'c',status:'AVAILABLE',search:['u']}],{query:'u',cluster:'c',status:'AVAILABLE',descending:false,page:1,pageSize:20});assert.deepEqual(relatedGPUReports(selected.rows[0].item,snapshot),[gpu]);});

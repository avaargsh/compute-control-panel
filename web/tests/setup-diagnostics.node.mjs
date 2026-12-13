import assert from 'node:assert/strict';
import { test } from 'node:test';
import { deriveSetupDiagnostics } from '../src/setup-diagnostics.ts';
const node = cluster_id => ({resource:{kind:'Node',cluster_id}});
const gpu = cluster_id => ({resource:{kind:'NodeGPUResource',cluster_id}});
test('Demo never establishes live connection', () => {
  assert.deepEqual(deriveSetupDiagnostics('demo', false, [node('demo')]), {state:'DEMO_ONLY',nodeCount:null,clusterCount:null});
});
test('unverified Live session withdraws counts', () => {
  assert.deepEqual(deriveSetupDiagnostics('live', false, [node('private')]), {state:'SESSION_REQUIRED',nodeCount:null,clusterCount:null});
});
test('verified empty or GPU-only snapshot is not registered-cluster evidence', () => {
  for (const items of [[],[gpu('gpu-only')]]) assert.deepEqual(deriveSetupDiagnostics('live', true, items), {state:'NO_NODE_OBSERVATIONS',nodeCount:0,clusterCount:0});
});
test('counts only Node observations and distinct observed cluster IDs', () => {
  assert.deepEqual(deriveSetupDiagnostics('live', true, [node('a'),node('a'),node('b'),gpu('c')]), {state:'NODE_OBSERVATIONS_READ',nodeCount:3,clusterCount:2});
});

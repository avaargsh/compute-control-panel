import { test } from 'node:test';
import assert from 'node:assert/strict';
import { parseGPUReference } from '../src/gpu-reference.ts';
const matched = (plugin, claim) => ({ state: 'MATCHED_REFERENCES', counts: { same_resource_plugin_references: plugin, namespace_claim_references: claim } });
test('preserves scoped positive reference counters including explicit zero', () => {
  assert.deepEqual(parseGPUReference(matched(0, 1)), matched(0, 1));
  assert.deepEqual(parseGPUReference(matched(65536, 0)), matched(65536, 0));
});
test('non-positive evidence has no counts', () => {
  for (const state of ['UNKNOWN', 'STALE', 'CONFLICT']) assert.deepEqual(parseGPUReference({ state }), { state });
});
test('rejects malformed, empty or out-of-bound positive counters', () => {
  for (const input of [null, [], {}, { state: 'AVAILABLE' }, { state: 'MATCHED_REFERENCES' }, matched(0, 0), matched(-1, 2), matched(1.5, 1), matched('1', 0), matched(65536, 1), matched(1, Infinity)]) assert.throws(() => parseGPUReference(input));
});
test('rejects fabricated device identity or counts on non-positive evidence', () => {
  for (const input of [{ state: 'UNKNOWN', counts: null }, { state: 'STALE', counts: matched(1, 0).counts }, { ...matched(1, 0), uuid: 'GPU-fake' }, { state: 'MATCHED_REFERENCES', counts: { ...matched(1, 0).counts, free_gpu: 1 } }]) assert.throws(() => parseGPUReference(input));
});

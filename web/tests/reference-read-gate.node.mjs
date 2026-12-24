import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createReferenceReadGate } from '../src/reference-read-gate.ts';

test('allows one in-flight read and releases it only once', () => {
  const gate = createReferenceReadGate();
  const first = gate.begin();
  assert.ok(first instanceof AbortController);
  assert.equal(gate.begin(), undefined);
  assert.equal(gate.finish(first), true);
  assert.equal(gate.finish(first), false);
  assert.ok(gate.begin() instanceof AbortController);
});
test('withdrawal aborts the active read and rejects late results', () => {
  const gate = createReferenceReadGate();
  const first = gate.begin();
  gate.cancel();
  assert.equal(first.signal.aborted, true);
  assert.equal(gate.finish(first), false);
});
test('an obsolete completion cannot release a newer read', () => {
  const gate = createReferenceReadGate();
  const first = gate.begin();
  gate.cancel();
  const second = gate.begin();
  assert.equal(gate.finish(first), false);
  assert.equal(gate.begin(), undefined);
  assert.equal(gate.finish(second), true);
});
test('cancel is idempotent and a fresh read remains possible', () => {
  const gate = createReferenceReadGate();
  gate.cancel();
  gate.cancel();
  const next = gate.begin();
  assert.equal(next.signal.aborted, false);
  assert.equal(gate.finish(next), true);
});

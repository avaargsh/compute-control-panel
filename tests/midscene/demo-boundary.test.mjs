import test from 'node:test';
import assert from 'node:assert/strict';
import { allowDemoRequest } from './demo-boundary.mjs';

const origin = 'http://127.0.0.1:8081';
test('only the known synthetic Demo GET routes are allowed', () => {
  for (const pathname of ['/', '/assets/app.js', '/assets/styles.css', '/api/v1/observations']) {
    assert.equal(allowDemoRequest(origin + pathname, 'GET'), true, pathname);
  }
});
test('mutations, live routes, other origins and ambiguous URLs fail closed', () => {
  for (const [url, method] of [
    [origin + '/', 'POST'], [origin + '/api/v1/observations', 'PUT'],
    [origin + '/api/v1/session', 'GET'], [origin + '/api/v1/deployments', 'GET'],
    [origin + '/?live=1', 'GET'], [origin + '/assets/app.js?x=1', 'GET'],
    [origin + '/assets/app.js#x', 'GET'], ['https://127.0.0.1:8081/', 'GET'],
    ['http://localhost:8081/', 'GET'], ['http://127.0.0.1:8082/', 'GET'],
    ['http://user@127.0.0.1:8081/', 'GET'], ['https://example.com/', 'GET'],
    ['file:///etc/passwd', 'GET'], ['ws://127.0.0.1:8081/', 'GET'],
    ['invalid', 'GET'], [origin + '/assets/../', 'GET'],
  ]) assert.equal(allowDemoRequest(url, method), false, url + ' ' + method);
});

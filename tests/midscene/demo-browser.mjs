import assert from 'node:assert/strict';
import { demoOrigin as origin, allowDemoRequest } from './demo-boundary.mjs';

export async function checkDemoSource() {
  const response = await fetch(origin + '/api/v1/observations', {
    redirect: 'error', signal: AbortSignal.timeout(5000),
  });
  if (!response.ok || (await response.json()).data_mode !== 'demo') {
    throw new Error('Expected synthetic CCP Demo endpoint');
  }
}

export async function restrictDemoSession(session) {
  await session.route('**/*', route =>
    allowDemoRequest(route.request().url(), route.request().method())
      ? route.continue() : route.abort());
  await session.routeWebSocket('**/*', ws => ws.close());
}

export async function verifyDemoPage(page, expected, signal) {
  const titles = { Dashboard: '资源总览', Clusters: '集群与节点', GPUs: 'GPU 资源上报' };
  assert.ok(Object.hasOwn(titles, expected), 'unknown page');
  signal?.throwIfAborted();
  await page.locator('#connection').filter({ hasText: /^本地模拟数据已就绪$/ }).waitFor({ state: 'visible', timeout: 10000 });
  await page.locator('.demo-banner').getByText('模拟数据 · 非真实 GPU 监控', { exact: true }).waitFor({ state: 'visible', timeout: 10000 });
  assert.equal(page.url(), origin + '/');
  assert.equal(await page.locator('#page-crumb').innerText(), expected);
  assert.equal(await page.locator('#page-title').innerText(), titles[expected]);
  assert.equal(await page.locator('nav button[aria-current="page"]').count(), 1);
  assert.equal(await page.locator('nav button[aria-current="page"]').getAttribute('data-page'), expected.toLowerCase());
  signal?.throwIfAborted();
}

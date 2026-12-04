import { defineProjectSetup, defineTestProject } from '@midscene/test/config';
import { createMidsceneNodes } from '@midscene/test/midscene';
import { PlaywrightAgent } from '@midscene/web/playwright/agent';
import { chromium } from 'playwright';
import { defineNode, z } from '@midscene/test';
import assert from 'node:assert/strict';
import { demoOrigin as origin, allowDemoRequest } from './demo-boundary.mjs';

const setup = defineProjectSetup({
  name: 'synthetic-demo',
  async setup({ onTeardown }) {
    for (const key of ['MIDSCENE_MODEL_BASE_URL', 'MIDSCENE_MODEL_API_KEY', 'MIDSCENE_MODEL_NAME', 'MIDSCENE_MODEL_FAMILY']) {
      if (!process.env[key]?.trim()) throw new Error('Missing model configuration: ' + key);
    }
    const response = await fetch(origin + '/api/v1/observations', {
      redirect: 'error', signal: AbortSignal.timeout(5000),
    });
    if (!response.ok || (await response.json()).data_mode !== 'demo') {
      throw new Error('Expected synthetic CCP Demo endpoint');
    }
    const browser = await chromium.launch({ headless: true });
    onTeardown(() => browser.close());
    const session = await browser.newContext({ serviceWorkers: 'block' });
    onTeardown(() => session.close());
    await session.route('**/*', route =>
      allowDemoRequest(route.request().url(), route.request().method())
        ? route.continue() : route.abort());
    const page = await session.newPage();
    const agent = new PlaywrightAgent(page);
    onTeardown(() => agent.destroy());
    return { agent, page };
  },
});
const verifyPage = defineNode({
  name: 'ccp.verifyPage',
  description: 'Verify actual Demo page and data readiness independently of the vision model.',
  inputSchema: z.strictObject({ page: z.enum(['Dashboard', 'Clusters', 'GPUs']) }),
  async execute({ context, input, signal }) {
    const { page } = context;
    const titles = { Dashboard: '资源总览', Clusters: '集群与节点', GPUs: 'GPU 资源上报' };
    signal.throwIfAborted();
    await page.locator('#connection').filter({ hasText: /^本地模拟数据已就绪$/ }).waitFor({ state: 'visible', timeout: 10000 });
    await page.locator('.demo-banner').getByText('模拟数据 · 非真实 GPU 监控', { exact: true }).waitFor({ state: 'visible', timeout: 10000 });
    assert.equal(page.url(), origin + '/');
    assert.equal(await page.locator('#page-crumb').innerText(), input.page);
    assert.equal(await page.locator('#page-title').innerText(), titles[input.page]);
    assert.equal(await page.locator('nav button[aria-current="page"]').count(), 1);
    assert.equal(await page.locator('nav button[aria-current="page"]').getAttribute('data-page'), input.page.toLowerCase());
    signal.throwIfAborted();
    return { summary: 'Independent Demo page verification passed', data: { page: input.page, mode: 'demo' } };
  },
});
export default defineTestProject({
  projects: [{ name: 'ccp-demo', setup, files: { include: ['cases/*.yaml'] } }],
  nodes: [...createMidsceneNodes({
    agentClass: PlaywrightAgent,
    getAgent: ({ context }) => context.agent,
  }), verifyPage],
});

import { defineProjectSetup, defineTestProject } from '@midscene/test/config';
import { createMidsceneNodes } from '@midscene/test/midscene';
import { PlaywrightAgent } from '@midscene/web/playwright/agent';
import { chromium } from 'playwright';

const origin = 'http://127.0.0.1:8081';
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
    await session.route('**/*', route => {
      const url = new URL(route.request().url());
      return url.origin === origin && route.request().method() === 'GET'
        ? route.continue() : route.abort();
    });
    const page = await session.newPage();
    const agent = new PlaywrightAgent(page);
    onTeardown(() => agent.destroy());
    return { agent };
  },
});
export default defineTestProject({
  projects: [{ name: 'ccp-demo', setup, files: { include: ['cases/*.yaml'] } }],
  nodes: createMidsceneNodes({
    agentClass: PlaywrightAgent,
    getAgent: ({ context }) => context.agent,
  }),
});

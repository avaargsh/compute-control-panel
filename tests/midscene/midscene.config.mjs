import { defineProjectSetup, defineTestProject } from '@midscene/test/config';
import { createMidsceneNodes } from '@midscene/test/midscene';
import { PlaywrightAgent } from '@midscene/web/playwright/agent';
import { chromium } from 'playwright';
import { defineNode, z } from '@midscene/test';
import { checkDemoSource, restrictDemoSession, verifyDemoPage } from './demo-browser.mjs';

const setup = defineProjectSetup({
  name: 'synthetic-demo',
  async setup({ onTeardown }) {
    for (const key of ['MIDSCENE_MODEL_BASE_URL', 'MIDSCENE_MODEL_API_KEY', 'MIDSCENE_MODEL_NAME', 'MIDSCENE_MODEL_FAMILY']) {
      if (!process.env[key]?.trim()) throw new Error('Missing model configuration: ' + key);
    }
    await checkDemoSource();
    const browser = await chromium.launch({ headless: true });
    onTeardown(() => browser.close());
    const session = await browser.newContext({ serviceWorkers: 'block' });
    onTeardown(() => session.close());
    await restrictDemoSession(session);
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
    await verifyDemoPage(context.page, input.page, signal);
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

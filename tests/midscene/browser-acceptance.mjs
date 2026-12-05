import { chromium } from 'playwright';
import assert from 'node:assert/strict';
import { mkdir } from 'node:fs/promises';
import { demoOrigin } from './demo-boundary.mjs';
import { checkDemoSource, restrictDemoSession, verifyDemoPage } from './demo-browser.mjs';

await checkDemoSource();
const browser = await chromium.launch({ headless: true, ...(process.env.CCP_TEST_CHROME ? { executablePath: process.env.CCP_TEST_CHROME } : {}) });
try {
  const context = await browser.newContext({ serviceWorkers: 'block', viewport: { width: 1280, height: 800 } });
  await restrictDemoSession(context);
  const page = await context.newPage();
  await page.goto(demoOrigin + '/');
  await mkdir('browser-evidence', { recursive: true });
  for (const [index, expected] of ['Dashboard', 'GPUs', 'Clusters', 'Dashboard'].entries()) {
    await page.locator('nav button[data-page="' + expected.toLowerCase() + '"]').click();
    await verifyDemoPage(page, expected);
    await page.screenshot({ path: 'browser-evidence/' + String(index + 1).padStart(2, '0') + '-' + expected + '.png' });
    console.log('deterministic_demo_page=PASS page=' + expected);
  }
  await assert.rejects(verifyDemoPage(page, 'GPUs'), { name: 'AssertionError' });
  await assert.rejects(page.evaluate(() => fetch('/api/v1/observations?live=1')));
  await assert.rejects(page.evaluate(() => fetch('/api/v1/observations', { method: 'POST' })));
  console.log('deterministic_demo_negative_checks=PASS visual_model=NOT_RUN physical_gpu=false');
} finally {
  await browser.close();
}

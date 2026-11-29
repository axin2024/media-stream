'use strict';

const assert = require('node:assert/strict');
const { join } = require('node:path');
const { chromium } = require(process.env.MEDIA_REHEARSAL_PLAYWRIGHT || 'playwright');

async function run() {
  const { MEDIA_STUDIO_TEST_ORIGIN: origin, MEDIA_INPUT_MONITOR_OWNER: owner, MEDIA_INPUT_MONITOR_VIEWER: viewer,
    MEDIA_INPUT_MONITOR_EVIDENCE: evidence, PLAYWRIGHT_CHROMIUM_EXECUTABLE: executablePath } = process.env;
  assert.match(origin, /^http:\/\/127\.0\.0\.1:\d+$/);
  const browser = await chromium.launch({ headless: true, executablePath });
  try {
    const connect = async (token, width) => {
      const page = await browser.newPage({ viewport: { width, height: 900 } });
      page.setDefaultTimeout(8000);
      await page.goto(origin);
      await page.locator('#token').fill(token);
      await page.getByRole('button', { name: '连接', exact: true }).press('Enter');
      await page.getByRole('button', { name: 'Acceptance studio', exact: true }).press('Enter');
      await page.waitForFunction(() => document.getElementById('active-source').textContent === '备路');
      return page;
    };
    const page = await connect(owner, 1440);
    const monitor = page.locator('#live-input-monitor');
    const primary = monitor.locator('[data-source="primary"]');
    const backup = monitor.locator('[data-source="backup"]');
    for (const width of [1440, 390]) {
      await page.setViewportSize({ width, height: 900 });
      await primary.getByText('主路 · 代际 1', { exact: true }).waitFor();
      await primary.getByText('已报告失联', { exact: true }).waitFor();
      await primary.getByText('末帧源时钟 960 ms', { exact: true }).waitFor();
      await backup.getByText('备路 · 代际 1', { exact: true }).waitFor();
      await backup.getByText('当前节目输入 · 已收到分片', { exact: true }).waitFor();
      await backup.getByText('末帧源时钟 16960 ms', { exact: true }).waitFor();
      assert.equal(await primary.getAttribute('data-active'), 'false');
      assert.equal(await backup.getAttribute('data-active'), 'true');
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width);
      if (evidence) await monitor.screenshot({path: join(evidence, `input-monitor-${width}.png`)});
    }
    const viewerPage = await connect(viewer, 390);
    assert.equal(await viewerPage.locator('#live-input-monitor').isVisible(), false);
  } finally {
    await browser.close();
  }
}

run().catch(error => { console.error(error.stack); process.exitCode = 1; });

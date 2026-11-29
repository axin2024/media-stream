'use strict';

const assert = require('node:assert/strict');
const { join } = require('node:path');
const { chromium } = require(process.env.MEDIA_REHEARSAL_PLAYWRIGHT || 'playwright');

async function run() {
  const origin = process.env.MEDIA_STUDIO_TEST_ORIGIN;
  const recording = process.env.MEDIA_QUALITY_RECORDING;
  const owner = process.env.MEDIA_QUALITY_OWNER;
  assert.match(origin, /^http:\/\/127\.0\.0\.1:\d+$/);
  assert.ok(owner && recording);
  const browser = await chromium.launch({ executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE || undefined });
  try {
    for (const width of [1440, 390]) {
      const page = await browser.newPage({ viewport: { width, height: 900 } });
      page.setDefaultTimeout(8000);
      await page.goto(origin);
      await page.locator('#token').fill(owner);
      await page.getByRole('button', { name: '连接', exact: true }).press('Enter');
      const result = page.waitForResponse(value => new URL(value.url()).pathname === '/api/sessions/' + recording + '/quality');
      await page.locator('#recordings').getByRole('button', { name: /^Acceptance studio.*已发布$/ }).press('Enter');
      const quality = await result;
      assert.equal(quality.status(), 200);
      const { playback_window: period } = await quality.json();
      const panel = page.locator('#quality-playback');
      await panel.getByRole('heading', { name: '播放质量 · 最近 15 分钟' }).waitFor();
      await panel.getByText(period.from, { exact: false }).waitFor();
      await panel.getByText(period.until, { exact: false }).waitFor();
      const rendition = name => panel.locator('section').filter({ has: page.getByRole('heading', { name, exact: true }) });
      const lower = rendition('360p');
      assert.deepEqual(await lower.locator('dd').allTextContents(), ['1 次', '0 毫秒', '1 次', '137 毫秒', '0 次']);
      await rendition('720p').getByText('无播放质量样本', { exact: true }).waitFor();
      await rendition('未识别清晰度').getByText('缺少起播样本', { exact: true }).waitFor();
      assert.equal(await rendition('未识别清晰度').locator('dd').last().textContent(), '1 次');
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      if (process.env.MEDIA_QUALITY_EVIDENCE) {
        await panel.screenshot({ path: join(process.env.MEDIA_QUALITY_EVIDENCE, `rendition-window-${width}.png`) });
      }
      await page.close();
      console.log(`${width}px · 360p 0 ms startup and 137 ms stall · 720p missing · unknown height 1 error`);
    }
  } finally {
    await browser.close();
  }
}

run().catch(error => { console.error(error); process.exitCode = 1; });

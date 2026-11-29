'use strict';

const assert = require('node:assert/strict');
const { writeFileSync } = require('node:fs');
const { join } = require('node:path');
const { chromium } = require(process.env.MEDIA_REHEARSAL_PLAYWRIGHT || 'playwright');

async function run() {
  const origin = process.env.MEDIA_STUDIO_TEST_ORIGIN;
  const id = process.env.MEDIA_DIRECTORY_CAPTURE;
  const evidence = process.env.MEDIA_RECORDING_DIRECTORY_EVIDENCE;
  assert.match(origin, /^http:\/\/127\.0\.0\.1:\d+$/);
  const browser = await chromium.launch({ executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE });
  const connect = async (token, width) => {
    const page = await browser.newPage({ viewport: { width, height: 900 } });
    page.setDefaultTimeout(10000);
    await page.goto(origin);
    await page.locator('#token').fill(token);
    await page.getByRole('button', { name: '连接', exact: true }).press('Enter');
    await page.locator('#recordings').getByRole('button', { name: /^Acceptance studio.*可播 · 已发布$/ }).waitFor();
    return page;
  };

  try {
    const viewer = await connect(process.env.MEDIA_DIRECTORY_VIEWER, 390);
    assert.equal(await viewer.locator('#recordings button').count(), 1);
    await viewer.close();

    const views = [];
    for (const width of [1440, 390]) {
      const page = await connect(process.env.MEDIA_DIRECTORY_EDITOR, width);
      const list = page.locator('#recordings');
      const live = list.getByRole('button', { name: /^Current studio.*录制中$/ });
      await list.getByRole('button', { name: /^Empty archive.*不可用 · 无媒体$/ }).waitFor();
      await live.press('Enter');
      await page.locator('#state').filter({ hasText: /^录制中$/ }).waitFor();
      const watch = page.locator('#watch:not([disabled])');
      await watch.waitFor();
      await page.locator('#player').evaluate((player) => { player.muted = true; });
      const [manifest] = await Promise.all([
        page.waitForResponse((response) => new URL(response.url()).pathname === `/media/live/${id}/index.m3u8`),
        watch.press('Enter'),
      ]);
      assert.equal(manifest.status(), 200);
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      if (evidence) await list.screenshot({ path: join(evidence, `recording-directory-${width}.png`) });
      await live.focus();
      views.push({ width, page, list });
    }

    console.log('recording');
    const checks = [];
    for (const { width, page, list } of views) {
      await page.bringToFront();
      const archived = list.getByRole('button', { name: /^Current studio.*可播 · 已发布$/ });
      await archived.waitFor();
      assert.equal(await archived.getAttribute('aria-pressed'), 'true');
      assert.ok(await archived.evaluate((button) => button === document.activeElement));
      assert.equal(await list.getByRole('button', { name: /^Current studio.*录制中$/ }).count(), 0);
      const [manifest] = await Promise.all([
        page.waitForResponse((response) => new URL(response.url()).pathname === `/media/vod/${id}/index.m3u8`),
        page.locator('#watch:not([disabled])').press('Enter'),
      ]);
      assert.equal(manifest.status(), 200);
      if (evidence) await list.screenshot({ path: join(evidence, `recording-archived-${width}.png`) });
      checks.push({ width, id, live: 200, vod: 200, unavailable: 'empty' });
    }
    const proof = { viewerPublishedOnly: true, checks };
    console.log(JSON.stringify(proof));
    if (evidence) writeFileSync(join(evidence, 'browser.json'), JSON.stringify(proof, null, 2) + '\n');
  } finally {
    await browser.close();
  }
}

run().catch((error) => { console.error(error); process.exitCode = 1; });

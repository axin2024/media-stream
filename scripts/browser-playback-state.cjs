'use strict';

const assert = require('node:assert/strict');
const { join } = require('node:path');
const { chromium } = require(process.env.MEDIA_REHEARSAL_PLAYWRIGHT || 'playwright');

async function run() {
  const origin = process.env.MEDIA_PLAYBACK_ORIGIN;
  const token = process.env.MEDIA_PLAYBACK_VIEWER;
  const recording = process.env.MEDIA_PLAYBACK_RECORDING;
  const evidence = process.env.MEDIA_PLAYBACK_EVIDENCE;
  if (!/^http:\/\/127\.0\.0\.1:\d+$/.test(origin) || !token || !recording) throw new Error('Set the local playback test fixture.');
  const browser = await chromium.launch({headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE});
  try {
    const pages = [];
    for (const width of [1440, 390]) {
      const page = await browser.newPage({viewport: {width, height: 900}});
      page.setDefaultTimeout(8500);
      const errors = [];
      page.on('pageerror', error => errors.push(error.message));
      const stage = page.locator('.stage');
      const control = stage.getByRole('button', {name: '开始播放'});
      const status = stage.locator('#player-availability');
      const video = stage.locator('video');
      await page.goto(origin);
      await page.locator('#token').fill(token);
      await page.getByRole('button', {name: '连接', exact: true}).press('Enter');
      await page.getByRole('button', {name: 'Reserved studio', exact: true}).press('Enter');
      await stage.getByRole('heading', {name: 'Reserved studio', exact: true}).waitFor();
      assert.equal(await status.textContent(), '当前频道尚无可播放内容。');
      assert.equal(await control.isDisabled(), true);
      assert.equal(await video.isVisible(), false);
      if (evidence) await stage.screenshot({path: join(evidence, `empty-channel-${width}.png`)});
      await page.locator('#recordings').getByRole('button', {name: /^Acceptance studio.*已发布$/}).press('Enter');
      await stage.getByRole('heading', {name: 'Acceptance studio', exact: true}).waitFor();
      await video.waitFor();
      await video.evaluate(node => { node.muted = true; });
      await control.press('Enter');
      await page.waitForFunction(() => document.querySelector('#player').currentTime > 0);
      pages.push({width, page, stage, control, status, video, errors});
    }
    console.log('viewing');
    const results = [];
    for (const {width, page, stage, control, status, video, errors} of pages) {
      await page.bringToFront();
      await page.waitForFunction(() => document.querySelector('#player-availability').textContent === '播放授权已失效，请重新连接。');
      assert.equal(await status.isVisible(), true);
      assert.equal(await control.isDisabled(), true);
      assert.equal(await video.isVisible(), false);
      assert.equal(await video.getAttribute('src'), null);
      assert.equal(await stage.locator('#selection-title').textContent(), 'Acceptance studio');
      assert.equal(await stage.locator('#state').textContent(), '授权失效');
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      assert.deepEqual(errors, []);
      if (evidence) await stage.screenshot({path: join(evidence, `expired-playback-${width}.png`)});
      results.push({width, empty_channel: 'Reserved studio', expired_channel: 'Acceptance studio', player_reset: true});
    }
    console.log(JSON.stringify({chromium: browser.version(), recording, checks: results}));
  } finally {
    await browser.close();
  }
}

run().catch(error => {
  console.error(error);
  process.exitCode = 1;
});

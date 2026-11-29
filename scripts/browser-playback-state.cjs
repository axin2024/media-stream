'use strict';

const assert = require('node:assert/strict');
const { writeFileSync } = require('node:fs');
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
      const startup = page.waitForResponse(response => response.request().method() === 'POST' &&
        new URL(response.url()).pathname === '/api/sessions/' + recording + '/quality' && response.request().postDataJSON()?.kind === 'startup');
      await control.press('Enter');
      await page.waitForFunction(() => document.querySelector('#player').currentTime > 0);
      const quality = stage.locator('#quality-level');
      const decoded = stage.locator('#decoded-quality');
      assert.equal(await quality.inputValue(), '-1');
      await page.waitForFunction(() => {
        const video = document.querySelector('#player');
        const quality = document.querySelector('#decoded-quality');
        return !quality.hidden && video.videoHeight > 0 && quality.textContent === '当前清晰度 ' + video.videoHeight + 'p';
      });
      const initialQuality = await decoded.textContent();
      const signal = await startup;
      assert.equal(signal.status(), 200);
      assert.equal(signal.request().postDataJSON().video_height, Number(initialQuality.match(/(\d+)p$/)[1]));
      if (evidence) await stage.screenshot({path: join(evidence, `decoded-quality-${width}.png`)});
      pages.push({width, page, stage, control, status, video, errors, initialQuality});
    }
    console.log('viewing');
    const results = [];
    for (const {width, page, stage, control, status, video, errors, initialQuality} of pages) {
      await page.bringToFront();
      await page.waitForFunction(() => document.querySelector('#player-availability').textContent === '播放授权已失效，请重新连接。');
      assert.equal(await status.isVisible(), true);
      assert.equal(await control.isDisabled(), true);
      assert.equal(await video.isVisible(), false);
      assert.equal(await video.getAttribute('src'), null);
      assert.equal(await stage.locator('#selection-title').textContent(), 'Acceptance studio');
      assert.equal(await stage.locator('#state').textContent(), '授权失效');
      assert.equal(await stage.locator('#decoded-quality').isVisible(), false);
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      assert.deepEqual(errors, []);
      if (evidence) await stage.screenshot({path: join(evidence, `expired-playback-${width}.png`)});
      results.push({width, empty_channel: 'Reserved studio', expired_channel: 'Acceptance studio', player_reset: true,
        automatic_quality: initialQuality});
    }
    if (process.env.MEDIA_PLAYBACK_WORKBENCH_VIEWER) {
      const {checkWorkbench} = require(join(process.env.V3_QA_DIR, 'workbench-qa.cjs'));
      const firstFrames = [];
      await checkWorkbench(chromium, browser, {
        project: 'media-stream', target: origin, output: join(evidence, 'workbench'),
        executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE,
        content: '#selection-title', control: '#watch', expectedText: 'Acceptance studio',
        prepare: async page => {
          await page.locator('#token').fill(process.env.MEDIA_PLAYBACK_WORKBENCH_VIEWER);
          await page.getByRole('button', {name: '连接', exact: true}).press('Enter');
          await page.locator('#recordings').getByRole('button', {name: /^Acceptance studio.*已发布$/}).press('Enter');
          await page.locator('#selection-title').filter({hasText: /^Acceptance studio$/}).waitFor();
          await page.locator('#watch:not([disabled])').waitFor();
        },
        exercise: async (page, mode) => {
          await page.locator('#watch').evaluate(watch => {
            const player = document.querySelector('#player');
            player.muted = true;
            watch.addEventListener('click', () => {
              const started = performance.now();
              player.requestVideoFrameCallback(now => { window.__v3FirstPlaybackFrameMs = now - started; });
            }, {once: true, capture: true});
          });
          await page.keyboard.press('Enter');
          await page.waitForFunction(() => document.querySelector('#player').currentTime > 0);
          await page.waitForFunction(() => Number.isFinite(window.__v3FirstPlaybackFrameMs));
          firstFrames.push({mode, milliseconds: await page.evaluate(() => Math.round(window.__v3FirstPlaybackFrameMs))});
        },
        milestones: ['navigation', 'independent viewer authentication', 'published recording title visible'],
      });
      writeFileSync(join(evidence, 'first-playback-frames.json'), `${JSON.stringify({recording, firstFrames}, null, 2)}\n`);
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

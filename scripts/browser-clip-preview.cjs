'use strict';

const assert = require('node:assert/strict');
const { writeFileSync } = require('node:fs');
const { join } = require('node:path');
const { chromium } = require(process.env.MEDIA_REHEARSAL_PLAYWRIGHT || 'playwright');

async function run() {
  const origin = process.env.MEDIA_STUDIO_TEST_ORIGIN;
  const recording = process.env.MEDIA_CLIP_RECORDING;
  const track = process.env.MEDIA_CLIP_TRACK;
  const evidence = process.env.MEDIA_CLIP_EVIDENCE;
  const browser = await chromium.launch({ executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE });
  const proof = [];
  try {
    for (const width of [1440, 390]) {
      const page = await browser.newPage({ viewport: { width, height: 900 } });
      await page.goto(origin);
      await page.locator('#token').fill(process.env.MEDIA_CLIP_EDITOR);
      await page.getByRole('button', { name: '连接', exact: true }).press('Enter');
      await page.locator('#recordings').getByRole('button', { name: /^Acceptance studio.*可播 · 已发布$/ }).press('Enter');
      const from = page.getByLabel('入点（秒）');
      const to = page.getByLabel('出点（秒）');
      const show = page.getByRole('button', { name: '预览字幕', exact: true });
      await page.getByLabel('字幕轨').selectOption(track);
      await from.fill('0.8');
      await to.fill('2.4');
      assert.equal(await page.locator('#clip-cut-points').innerText(), '入点 0.8 秒 · 出点 2.4 秒');
      assert.equal(await page.locator('#clip-recording-duration').innerText(), '回放 3 秒');
      const fraction = await page.locator('#clip-range').evaluate(element => element.offsetWidth / element.parentElement.offsetWidth);
      assert.ok(Math.abs(fraction - 1.6 / 3) < .02, 'highlighted interval should match the cut points');

      const [response] = await Promise.all([
        page.waitForResponse(res => new URL(res.url()).pathname === `/api/recordings/${recording}/captions/${track}/preview`),
        show.press('Enter'),
      ]);
      assert.equal(response.status(), 200);
      assert.deepEqual(await response.json(), [
        { start_ms: 0, end_ms: 1000, text: 'Switch' },
        { start_ms: 1200, end_ms: 1600, text: 'End' },
      ]);
      const position = page.getByLabel('剪辑内预览位置');
      const caption = page.locator('#clip-caption-cue');
      await caption.getByText('Switch', { exact: true }).waitFor();
      await position.press('End');
      assert.equal(await caption.innerText(), 'End');
      assert.equal(await position.getAttribute('aria-valuetext'), '1.599 秒');
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth === innerWidth));
      if (evidence) await page.locator('#edit-form').screenshot({ path: join(evidence, `clip-preview-${width}.png`) });

      await to.fill('0.7');
      assert.ok(await show.isDisabled());
      assert.ok(await position.isHidden());
      proof.push({ width, recording, track, from: 800, to: 2400, captions: ['Switch', 'End'], keyboardScrub: true, invalidatedOnChange: true });
      await page.close();
    }
    console.log(JSON.stringify(proof));
    if (evidence) writeFileSync(join(evidence, 'clip-preview.json'), JSON.stringify(proof, null, 2) + '\n');
  } finally {
    await browser.close();
  }
}

run().catch((error) => { console.error(error); process.exitCode = 1; });

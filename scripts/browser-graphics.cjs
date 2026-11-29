'use strict';

const assert = require('node:assert/strict');
const {join} = require('node:path');
const {chromium} = require(process.env.MEDIA_REHEARSAL_PLAYWRIGHT || 'playwright');

async function main() {
  const {STUDIO_TEST_URL: origin, STUDIO_TEST_TOKEN: token, STUDIO_TEST_PRODUCTION: production,
    STUDIO_TEST_EVIDENCE: evidence, PLAYWRIGHT_CHROMIUM_EXECUTABLE: executablePath} = process.env;
  assert.ok(origin?.startsWith('http://127.0.0.1:') && production && token);
  const browser = await chromium.launch({headless: true, executablePath});
  try {
    const page = await browser.newPage({baseURL: origin, viewport: {width: 1440, height: 900}});
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    const graphics = page.locator('#production-graphics');
    const form = graphics.locator('form');
    const target = form.locator('#production-graphic-target');
    const result = graphics.locator('#production-graphic-result');
    const image = result.locator('img');
    const path = '/api/productions/' + production + '/overlays';
    await page.goto('/');
    await page.locator('#token').fill(token);
    await page.getByRole('button', {name: '连接', exact: true}).click();
    await page.locator('#show-production').click();
    await page.locator('#production-select').selectOption(production);
    await form.getByLabel('文字', {exact: true}).fill('Studio guest');
    await form.getByLabel(/上屏时码/).fill('00:00:05:00');
    const preview = form.getByRole('button', {name: '预览图层'});
    const template = form.locator('select[name="template"]');
    const checkGuide = async (label, screen, border, gap) => {
      await target.getByText('目标图层 · ' + label, {exact: true}).waitFor();
      await preview.press('Enter');
      await image.waitFor();
      await image.evaluate(img => img.decode());
      const pixels = await image.evaluate((img, points) => {
        const canvas = document.createElement('canvas');
        canvas.width = img.naturalWidth;
        canvas.height = img.naturalHeight;
        const brush = canvas.getContext('2d');
        brush.drawImage(img, 0, 0);
        return points.map(([x, y]) => Array.from(brush.getImageData(x, y, 1, 1).data));
      }, [border, gap]);
      assert.deepEqual(pixels[0], [148, 218, 220, 255]);
      assert.notDeepEqual(pixels[1], pixels[0]);
      if (evidence) await graphics.screenshot({path: join(evidence, screen)});
    };
    await checkGuide('字幕条', 'graphics-lower-third-1440.png', [798 - 2, 596], [798 - 2, 607]);
    await template.selectOption('logo');
    assert.equal(await result.isVisible(), false);
    await checkGuide('文字台标', 'graphics-logo-1440.png', [912, 44], [912, 55]);
    await template.selectOption('lower_third');
    await page.setViewportSize({width: 390, height: 900});
    await checkGuide('字幕条', 'graphics-lower-third-390.png', [48, 596], [48, 607]);
    const committed = page.waitForResponse(response => response.url().endsWith(path) && response.request().method() === 'POST');
    await form.getByRole('button', {name: '安排上屏'}).press('Enter');
    const added = await committed;
    assert.equal(added.status(), 201);
    const overlay = await added.json();
    assert.equal(overlay.template, 'lower_third');
    assert.equal(overlay.on_frame, 125);
    assert.equal(overlay.off_frame, 250);
    const listed = graphics.locator('#production-graphic-list').getByText(overlay.overlay_id, {exact: false});
    await listed.waitFor();
    assert.match(await listed.textContent(), /00:00:05:00 – 00:00:10:00/);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 390);
    if (evidence) await graphics.screenshot({path: join(evidence, 'graphics-scheduled-390.png')});
    assert.deepEqual(errors, []);
    process.stdout.write(JSON.stringify(overlay) + '\n');
  } finally {
    await browser.close();
  }
}
main().catch(error => {
  console.error(error.stack);
  process.exitCode = 1;
});

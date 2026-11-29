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
    const path = '/api/productions/' + production + '/rundown';
    const headers = {Authorization: 'Bearer ' + token};
    const list = page.locator('#production-rundown-list');
    const section = page.locator('section[aria-labelledby="production-rundown-title"]');
    const item = id => list.locator('[data-item="' + id + '"]');
    const order = () => list.locator('[data-item]').evaluateAll(rows => rows.map(row => row.dataset.item));
    const snapshot = async () => {
      const response = await page.request.get(path, {headers});
      assert.equal(response.status(), 200);
      return response.json();
    };
    const submit = async (control, status) => {
      const response = page.waitForResponse(res => res.url().endsWith(path) && res.request().method() === 'PUT');
      await control.press('Enter');
      const result = await response;
      assert.equal(result.status(), status);
      return result.json();
    };
    async function sticky() {
      const clock = section.locator('.rundown-clock');
      await section.evaluate(node => scrollTo(0, scrollY + node.getBoundingClientRect().top + 110));
      await page.waitForFunction(() => Math.abs(document.querySelector('.rundown-clock').getBoundingClientRect().top) < 2);
      assert.equal(await clock.getByText('待开播', {exact: true}).count(), 1);
      assert.match(await clock.locator('#production-rundown-next').textContent(), /^Live desk/);
    }

    await page.goto('/');
    await page.locator('#token').fill(token);
    await page.getByRole('button', {name: '连接', exact: true}).click();
    await page.locator('#show-production').click();
    await page.locator('#production-select').selectOption(production);
    await item('live').waitFor();
    const original = await snapshot();
    assert.deepEqual(await order(), ['live', 'MOVABLE', 'AD']);
    await sticky();
    await section.evaluate(node => node.scrollIntoView({block: 'start'}));
    await item('MOVABLE').locator('.rundown-drag').dragTo(item('live').locator('.rundown-drag'));
    assert.deepEqual(await order(), ['MOVABLE', 'live', 'AD']);
    assert.equal(await item('live').locator('[data-plan]').textContent(), '00:00:00:00');
    assert.equal(await item('live').locator('[data-estimate]').textContent(), '00:00:04:00 · 晚 100 帧');
    if (evidence) await section.screenshot({path: join(evidence, 'rundown-drag-1440.png')});
    const save = page.locator('#production-rundown-save');
    const rearranged = await submit(save, 200);
    assert.equal(rearranged.rundown_rev, original.rundown_rev + 1);
    assert.deepEqual((await snapshot()).items.map(value => [value.id, value.in_frame]), [['MOVABLE', 0], ['live', 100], ['AD', 1000]]);
    await page.locator('#production-rundown-next').getByText('Segments · 00:00:00:00', {exact: true}).waitFor();

    await page.setViewportSize({width: 390, height: 900});
    await item('live').getByRole('button', {name: 'Live desk · 上移'}).press('Enter');
    assert.deepEqual(await order(), ['live', 'MOVABLE', 'AD']);
    const lower = item('live').getByRole('button', {name: 'Live desk · 下移'});
    assert.equal(await lower.evaluate(button => document.activeElement === button), true);
    const restored = await submit(save, 200);
    assert.deepEqual(restored.items, original.items);
    const extension = page.locator('#production-extension-form');
    await extension.getByLabel('延长秒数').fill('34');
    const rejected = await submit(extension.getByRole('button', {name: '检查并顺延'}), 409);
    assert.deepEqual(rejected.conflict_items, [{item_id: 'MOVABLE', against_id: 'AD', overlap_frames: 50}]);
    await page.locator('#production-rundown-conflict').getByText(/重叠 50 帧/).waitFor();
    assert.equal(await item('MOVABLE').locator('[data-plan]').textContent(), '00:00:04:00');
    assert.equal(await item('MOVABLE').locator('[data-estimate]').textContent(), '00:00:38:00 · 晚 850 帧');
    assert.equal(await item('AD').locator('[data-estimate]').textContent(), '00:00:40:00');
    assert.equal((await snapshot()).rundown_rev, restored.rundown_rev);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 390);
    await sticky();
    if (evidence) await section.screenshot({path: join(evidence, 'rundown-conflict-390.png')});
    assert.deepEqual(errors, []);
    process.stdout.write(JSON.stringify({widths: [1440, 390], original: original.rundown_rev,
      reordered: rearranged.rundown_rev, restored: restored.rundown_rev, conflict: rejected.conflict_items, fixed_frame: 1000}) + '\n');
  } finally {
    await browser.close();
  }
}
main().catch(error => {
  console.error(error.stack);
  process.exitCode = 1;
});

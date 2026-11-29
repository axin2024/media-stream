'use strict';

const assert = require('node:assert/strict');
const { writeFileSync } = require('node:fs');
const { join } = require('node:path');
const { chromium } = require(process.env.MEDIA_REHEARSAL_PLAYWRIGHT || 'playwright');

const origin = process.env.MEDIA_STUDIO_TEST_ORIGIN;
const output = process.env.MEDIA_GRANTS_EVIDENCE;
const labels = { primary: '主路', backup: '备路' };
const code = (page, source) => page.locator('#grant-value-' + source);
const button = (page, name) => page.getByRole('button', { name, exact: true });

async function login(page, token) {
  await page.goto(origin);
  await page.locator('#token').fill(token);
  await button(page, '连接').press('Enter');
  await page.getByRole('heading', { name: '直播工作台' }).waitFor();
  await page.waitForFunction(() => document.getElementById('notice').textContent.startsWith('已连接'));
}

async function reserve(page, key, title) {
  if (!(await page.locator('#channel-form').isVisible())) {
    await page.locator('#channel-form-section summary').press('Enter');
  }
  await page.getByLabel('频道键').fill(key);
  await page.getByLabel('节目标题').fill(title);
  await button(page, '保存预约').press('Enter');
  await page.getByRole('heading', { name: title, exact: true }).waitFor();
}

async function submit(page, label, path, status) {
  const completed = page.waitForResponse((response) =>
    new URL(response.url()).pathname === path && response.request().method() === 'POST');
  await button(page, label).press('Enter');
  const response = await completed;
  assert.equal(response.status(), status);
  return response.json();
}

async function verifyMasked(page, source, grant, session, channel) {
  await button(page, '显示' + labels[source] + '凭据').waitFor();
  const locator = code(page, source);
  const row = page.locator(`#grant-list [data-source="${source}"]`);
  assert.equal(await locator.textContent(), '••••••••');
  assert.equal(await row.locator('time').getAttribute('datetime'), grant.expires);
  assert.ok((await row.innerText()).includes(`频道 ${channel} · 会话 ${session} · 第 ${grant.generation} 代`));
  assert.ok(!(await page.locator('body').textContent()).includes(grant.secret), 'A masked credential appeared in the page');
}

async function reveal(page, source, grant) {
  await button(page, '显示' + labels[source] + '凭据').press('Enter');
  assert.ok((await code(page, source).textContent()) === grant.secret, 'Rendered grant differed from its API receipt');
  assert.equal(await button(page, '隐藏' + labels[source] + '凭据').getAttribute('aria-expanded'), 'true');
}

async function run() {
  assert.match(origin, /^http:\/\/127\.0\.0\.1:\d+$/);
  const browser = await chromium.launch({
    headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE || undefined,
  });
  try {
    const page = await browser.newPage({ viewport: { width: 390, height: 844 } });
    const errors = [];
    page.on('pageerror', (error) => errors.push(error.message));
    page.setDefaultTimeout(8000);
    await login(page, process.env.MEDIA_GRANTS_OWNER);
    await reserve(page, 'grant-studio', 'Credential test studio');
    const opened = await submit(page, '打开会话', '/api/channels/grant-studio/sessions', 201);
    const session = opened.session.id;
    for (const source of Object.keys(labels)) {
      await verifyMasked(page, source, opened.inputs[source], session, 'grant-studio');
    }
    await reveal(page, 'primary', opened.inputs.primary);
    await verifyMasked(page, 'backup', opened.inputs.backup, session, 'grant-studio');
    await button(page, '隐藏主路凭据').press('Enter');
    await verifyMasked(page, 'primary', opened.inputs.primary, session, 'grant-studio');
    await reveal(page, 'primary', opened.inputs.primary);
    const rotated = await submit(page, '轮换凭据', `/api/sessions/${session}/inputs/primary/rotate`, 200);
    assert.equal(rotated.generation, 2);
    assert.ok(rotated.secret !== opened.inputs.primary.secret, 'Rotation reused the old credential');
    await verifyMasked(page, 'primary', rotated, session, 'grant-studio');
    await verifyMasked(page, 'backup', opened.inputs.backup, session, 'grant-studio');
    assert.ok(!(await page.locator('body').textContent()).includes(opened.inputs.primary.secret), 'The old credential remained after rotation');
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 390);
    if (output) await page.locator('#grants').screenshot({ path: join(output, 'masked-grants-390.png') });

    await reveal(page, 'primary', rotated);
    await submit(page, '结束并归档', `/api/sessions/${session}/end`, 202);
    await page.locator('#grants').waitFor({ state: 'hidden' });
    assert.equal(await page.locator('#grant-list li').count(), 0);
    await reserve(page, 'grant-studio-two', 'Second credential test studio');
    const second = await submit(page, '打开会话', '/api/channels/grant-studio-two/sessions', 201);
    await reveal(page, 'backup', second.inputs.backup);
    await button(page, 'Credential test studio').press('Enter');
    await page.locator('#grants').waitFor({ state: 'hidden' });
    assert.equal(await page.locator('#grant-list li').count(), 0);
    await button(page, '退出').press('Enter');
    await page.locator('#login').waitFor();

    const viewer = await browser.newPage();
    await login(viewer, process.env.MEDIA_GRANTS_VIEWER);
    await button(viewer, 'Second credential test studio').press('Enter');
    await viewer.getByRole('heading', { name: 'Second credential test studio' }).waitFor();
    await viewer.locator('#stream-facts').waitFor();
    assert.equal(await viewer.locator('#live-actions').isVisible(), false);
    assert.equal(await viewer.locator('#grants').isVisible(), false);
    assert.deepEqual(errors, []);

    const proof = { browser: browser.version(), viewport: 390, channel: 'grant-studio', session,
      primary_generation: rotated.generation, backup_generation: opened.inputs.backup.generation,
      primary_expires: rotated.expires, default_masked: true, keyboard_reveal_and_hide: true,
      cleared_on_end_and_selection_change: true, viewer_controls_hidden: true };
    if (output) writeFileSync(join(output, 'scope-and-rotation.json'), JSON.stringify(proof, null, 2) + '\n');
    process.stdout.write(JSON.stringify(proof) + '\n');
  } finally {
    await browser.close();
  }
}

run().catch((error) => { process.stderr.write(String(error.stack || error) + '\n'); process.exitCode = 1; });

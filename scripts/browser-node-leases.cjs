'use strict';

const assert = require('node:assert/strict');
const { writeFileSync } = require('node:fs');
const { join } = require('node:path');
const { chromium } = require(process.env.MEDIA_REHEARSAL_PLAYWRIGHT || 'playwright');

async function run() {
  const origin = process.env.MEDIA_STUDIO_TEST_ORIGIN;
  const phase = process.env.MEDIA_NODES_PHASE;
  const output = process.env.MEDIA_NODES_EVIDENCE;
  assert.match(origin, /^http:\/\/127\.0\.0\.1:\d+$/);
  assert.ok(phase === 'active' || phase === 'expired');
  const browser = await chromium.launch({
    headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE || undefined,
  });
  try {
    const page = await browser.newPage({ viewport: { width: 390, height: 844 } });
    page.setDefaultTimeout(8000);
    await page.goto(origin);
    await page.locator('#token').fill(process.env.MEDIA_NODES_OPERATOR);
    const loaded = page.waitForResponse(response => new URL(response.url()).pathname === '/api/ops/nodes');
    await page.getByRole('button', { name: '连接', exact: true }).press('Enter');
    const response = await loaded;
    assert.equal(response.status(), 200);
    const nodes = await response.json();
    const tested = nodes.find(node => node.id === 'lease-monitor');
    assert.equal(tested.slots, 1);
    const active = phase === 'active' ? 1 : 0;
    const expired = phase === 'expired' ? 1 : 0;
    assert.deepEqual([tested.transcode_leases, tested.edit_leases, tested.expired_leases], [active, 0, expired]);
    const row = page.locator('#nodes li').filter({ hasText: 'lease-monitor' });
    await row.waitFor();
    const label = phase === 'active' ? '并发已满' : '空闲';
    const text = await row.innerText();
    assert.ok(text.includes(`lease-monitor · ${label}`));
    assert.ok(text.includes(`并发 ${active} / 1 · 转码 ${active} · 剪辑 0 · 过期未接管 ${expired}`));
    assert.ok(text.includes(`最近心跳 ${tested.last_seen.replace('T', ' ').slice(0, 19)} UTC`));
    await page.getByText('disabled-node · 已禁用', { exact: true }).waitFor();
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 390);
    const proof = { phase, browser: browser.version(), viewport: 390, node: tested, label };
    if (output) {
      await page.locator('#node-operations').screenshot({ path: join(output, `${phase}-390.png`) });
      writeFileSync(join(output, `${phase}.json`), JSON.stringify(proof, null, 2) + '\n');
    }
    process.stdout.write(JSON.stringify(proof) + '\n');
  } finally {
    await browser.close();
  }
}

run().catch((error) => { process.stderr.write(String(error.stack || error) + '\n'); process.exitCode = 1; });

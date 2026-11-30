'use strict';

const assert = require('node:assert/strict');
const {join} = require('node:path');
const {chromium} = require(process.env.MEDIA_STREAM_TEST_PLAYWRIGHT || 'playwright');
const root = process.env.STUDIO_TEST_URL;
const token = process.env.STUDIO_TEST_TOKEN;
const production = process.env.STUDIO_TEST_PRODUCTION;
const digest = process.env.STUDIO_TEST_DIGEST;
const [from, to] = (process.env.STUDIO_TEST_RANGE || '').split(',').map(Number);
const activeEpoch = Number(process.env.STUDIO_TEST_ACTIVE_EPOCH || 0);

function timecode(frame) {
  const seconds = Math.floor(frame / 25);
  return [Math.floor(seconds / 3600), Math.floor(seconds / 60) % 60, seconds % 60, frame % 25]
    .map(value => String(value).padStart(2, '0')).join(':');
}

async function checkActiveLease(page) {
  const lease = page.locator('#production-lease-state');
  const pattern = /^有效 · 剩余 (\d+) 秒$/;
  const seconds = async () => Number((await lease.textContent()).match(pattern)?.[1]);
  await page.waitForFunction(() => document.querySelector('#production-state')?.dataset.onAir === 'true');
  assert.equal(await page.locator('#production-controller').textContent(), 'relief-director');
  assert.equal(Number(await page.locator('#production-control-epoch').textContent()), activeEpoch);
  assert.equal(await page.locator('#production-continuity-source').textContent(), 'Continuity · CONT · 垫片');
  const desktop = await seconds();
  assert(desktop > 0 && desktop <= 100);
  const evidence = process.env.MEDIA_STREAM_TEST_MONITOR_EVIDENCE;
  if (evidence) await page.locator('#production-control').screenshot({path: join(evidence, 'active-lease-1440.png')});
  await page.setViewportSize({width: 390, height: 900});
  await page.waitForFunction(previous => {
    const value = document.querySelector('#production-lease-state').textContent.match(/^有效 · 剩余 (\d+) 秒$/);
    return value && Number(value[1]) < previous;
  }, desktop, {timeout: 8000});
  const mobile = await seconds();
  assert(mobile > 0 && mobile < desktop);
  assert.equal(Number(await page.locator('#production-control-epoch').textContent()), activeEpoch);
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  if (evidence) await page.locator('#production-control').screenshot({path: join(evidence, 'active-lease-390.png')});
  console.log(JSON.stringify({live_control_epoch: activeEpoch, holder: 'relief-director', fallback_slot: 'CONT',
    remaining_seconds: {desktop, mobile}}));
}

async function run() {
  assert(root && token && production && (activeEpoch || (digest && to > from)));
  const browser = await chromium.launch({
    executablePath: process.env.MEDIA_STREAM_TEST_CHROME || undefined,
    headless: true,
    args: ['--autoplay-policy=no-user-gesture-required'],
  });
  try {
    const page = await browser.newPage({viewport: {width: 1440, height: 960}});
    const pageErrors = [];
    page.on('pageerror', error => pageErrors.push(error.message));
    const mediaResponses = [];
    page.on('response', response => {
      if (response.url().includes('/media/')) mediaResponses.push([new URL(response.url()).pathname, response.status()]);
    });
    await page.goto(root);
    await page.getByLabel('访问凭据').fill(token);
    await page.getByRole('button', {name: '连接', exact: true}).click();
    await page.getByRole('button', {name: '制作导播', exact: true}).click();
    await page.locator('#production-select').selectOption(production);
    if (activeEpoch) {
      await checkActiveLease(page);
      return;
    }
    await page.locator('#production-state').getByText('已封存', {exact: true}).waitFor();
    assert.match(await page.locator('#production-program').textContent(), /CAM-B/);
    assert.match(await page.locator('#production-preview-fact').textContent(), /CAM-B/);
    assert.equal(await page.locator('#production-state').getAttribute('data-on-air'), 'false');
    const headers = {Authorization: 'Bearer ' + token};
    const productionPath = new URL('/api/productions/' + production, root).href;
    const snapshot = await (await page.request.get(productionPath, {headers})).json();
    const slots = await (await page.request.get(productionPath + '/slots', {headers})).json();
    const continuity = slots.find(slot => slot.slot_id === snapshot.fallback_slot);
    const leaseSummary = {
      holder: await page.locator('#production-controller').textContent(),
      epoch: Number(await page.locator('#production-control-epoch').textContent()),
      state: await page.locator('#production-lease-state').textContent(),
      fallback: await page.locator('#production-continuity-source').textContent(),
    };
    assert.equal(leaseSummary.holder, snapshot.controller);
    assert.equal(leaseSummary.epoch, snapshot.control_epoch);
    assert.equal(leaseSummary.state, '已结束');
    assert.equal(leaseSummary.fallback, continuity.title + ' · ' + continuity.slot_id + ' · 垫片');
    assert.equal(await page.locator('#production-claim').isDisabled(), true);
    await page.waitForFunction(() => document.querySelectorAll('#production-monitors video').length === 4);
    const finalFrames = [['CAM-A', 1205, 1304], ['CAM-B', 1200, 1299]];
    for (const [id, start, end] of finalFrames) {
      const slot = slots.find(value => value.slot_id === id);
      assert.equal(slot.last_source_frame, start);
      assert.equal(slot.last_received_frame, end);
      await page.locator('[data-slot="' + id + '"]').getByRole('heading', {name: new RegExp(id)}).waitFor();
      const facts = page.locator('[data-slot="' + id + '"] p');
      assert.match(await facts.first().textContent(), /已收到信号/);
      assert.ok((await facts.first().textContent()).includes('最后帧源时码 ' + timecode(end) + ' · 第 ' + end + ' 帧'));
      assert.match(await facts.nth(1).textContent(), /节目声道/);
    }
    assert.match(await page.locator('[data-slot="CAM-A"] p').first().textContent(), /-200 ms/);
    await page.getByRole('button', {name: '载入预监', exact: true}).click();
    await page.waitForFunction(() => Array.from(document.querySelectorAll('#production-monitors video'))
      .every(video => video.readyState >= 2 && video.videoWidth === 480 && video.currentTime > 0));
    await page.waitForFunction(() => {
      const preview = document.querySelector('#production-preview-video');
      return preview.readyState >= 2 && preview.currentTime > 0 && preview.muted && !preview.hidden;
    });
    assert.equal(await page.locator('[data-slot="CAM-B"]').getAttribute('data-preview'), 'true');
    const second = page.locator('[data-slot="CAM-B"]');
    const listen = second.getByRole('button', {name: '试听'});
    await listen.focus();
    await page.keyboard.press('Enter');
    assert.deepEqual(await page.locator('#production-monitors video').evaluateAll(videos => videos.map(video => video.muted)), [true, false, true, true]);
    await page.keyboard.press('Enter');
    await page.getByRole('button', {name: '播放主输出'}).click();
    await page.waitForFunction(() => document.querySelector('#production-video').readyState >= 2);

    await page.getByRole('button', {name: '读取实际播出单'}).click();
    const fallback = page.locator('#production-asrun-list li[data-reason="source_unavailable"]');
    await fallback.first().waitFor();
    const boundaries = await fallback.evaluateAll(nodes => nodes.map(node => [Number(node.dataset.start), Number(node.dataset.end)]));
    assert.equal(boundaries[0][0], from);
    assert.equal(boundaries.at(-1)[1], to);
    assert.equal(boundaries.reduce((total, [start, end]) => total + end-start, 0), to-from);
    const archive = page.locator('#production-archive-form');
    const rowLink = fallback.first().getByRole('button', {name: '查看该段录像'});
    await rowLink.focus();
    await page.keyboard.press('Enter');
    await page.waitForFunction(() => document.activeElement.id === 'production-archive-play');
    assert.equal(await archive.getByLabel('起始时码').inputValue(), timecode(boundaries[0][0]));
    assert.equal(await archive.getByLabel('结束时码').inputValue(), timecode(boundaries[0][1]));
    assert.match(await fallback.first().textContent(), /实播.*计划开点.*\+\d+ 帧.*目标源.*CAM-A/);
    await archive.getByLabel('起始时码').fill(timecode(from));
    await archive.getByLabel('结束时码').fill(timecode(to));
    await archive.getByRole('button', {name: '核验所选区间'}).click();
    await page.waitForFunction(expected => document.querySelector('#production-archive-status').dataset.digest === expected, digest);
    assert.match(await page.locator('#production-archive-status').textContent(), /完整/);
    await page.getByRole('button', {name: '播放所选区间'}).click();
    await page.waitForFunction(() => {
      const video = document.querySelector('#production-archive-video');
      return video.readyState >= 2 && video.currentTime > 0 && Math.abs(video.duration - 10) <= 0.15;
    });
    assert(mediaResponses.some(([path, status]) => path.startsWith('/media/archive/') && status === 200));
    assert(mediaResponses.some(([path, status]) => path.includes('/parts/720p/') && status === 200));
    const downloadPromise = page.waitForEvent('download');
    await page.getByRole('button', {name: '导出交付清单'}).click();
    const download = await downloadPromise;
    assert.equal(download.suggestedFilename(), 'archive-' + production + '.json');
    const wavPromise = page.waitForEvent('download');
    await page.getByRole('button', {name: '下载节目声轨 WAV'}).click();
    const wav = await wavPromise;
    assert.equal(wav.suggestedFilename(), `programme-${production}-${from}-${to}.wav`);
    assert.equal(await wav.failure(), null);
    if (process.env.MEDIA_STREAM_TEST_MONITOR_EVIDENCE) {
      for (const width of [1440, 390]) {
        await page.setViewportSize({width, height: 844});
        await second.screenshot({path: join(process.env.MEDIA_STREAM_TEST_MONITOR_EVIDENCE, `camera-b-${width}.png`)});
        await page.locator('#production-control').screenshot({
          path: join(process.env.MEDIA_STREAM_TEST_MONITOR_EVIDENCE, `control-${width}.png`),
        });
      }
    }
    await page.setViewportSize({width: 390, height: 844});
    const last = fallback.last();
    await last.getByRole('button', {name: '查看该段录像'}).click();
    await page.waitForFunction(() => document.activeElement.id === 'production-archive-play');
    assert.equal(await archive.getByLabel('起始时码').inputValue(), timecode(boundaries.at(-1)[0]));
    assert.equal(await archive.getByLabel('结束时码').inputValue(), timecode(boundaries.at(-1)[1]));
    if (process.env.MEDIA_STREAM_TEST_MONITOR_EVIDENCE) {
      await last.screenshot({path: join(process.env.MEDIA_STREAM_TEST_MONITOR_EVIDENCE, 'as-run-outage-390.png')});
      await page.locator('#production-archive-form').screenshot({path: join(process.env.MEDIA_STREAM_TEST_MONITOR_EVIDENCE, 'as-run-selected-range-390.png')});
    }
    await page.waitForFunction(() => !document.querySelector('#production-preview-panel').open);
    await page.locator('#production-preview-panel summary').focus();
    await page.keyboard.press('Enter');
    await page.waitForFunction(() => document.querySelector('#production-preview-panel').open);
    for (const width of [390, 320]) {
      await page.setViewportSize({width, height: 844});
      const overflow = await page.evaluate(() => {
        if (document.documentElement.scrollWidth <= innerWidth) return [];
        const elements = [...document.querySelectorAll('body *')].filter(element => element.getBoundingClientRect().right > innerWidth + 1)
          .slice(0, 10).map(element => [element.tagName, element.id, element.getAttribute('name'), element.getBoundingClientRect().right]);
        return [document.documentElement.scrollWidth, ...elements];
      });
      assert.deepEqual(overflow, [], `Page overflow at ${width}px`);
    }
    assert.deepEqual(pageErrors, []);
    console.log(JSON.stringify({browser: browser.version(), monitors: 4, alignment_ms: -200, programme_playable: true, preview_playable: true,
      verified_slate_intervals: boundaries, archive_digest: digest, archive_playable: true, download: true, wav_download: true, row_navigation: true,
      source_last_frames: Object.fromEntries(finalFrames.map(([id, , end]) => [id, end])), preview_audio: 'CAM-B',
      lease: leaseSummary, viewport_widths: [1440, 390, 320], page_errors: 0}));
  } finally {
    await browser.close();
  }
}

run().catch(error => {
  console.error(error.message);
  process.exitCode = 1;
});

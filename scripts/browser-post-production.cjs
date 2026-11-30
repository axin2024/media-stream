const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {chromium} = require(process.env.MEDIA_PLAYWRIGHT || 'playwright');

(async () => {
  const {POST_ORIGIN, POST_PRODUCTION, POST_EDITOR, POST_VIEWER, POST_CLIP, POST_REPLAY, POST_SOURCE,
    MEDIA_STREAM_TEST_POST_EVIDENCE, MEDIA_CHROME} = process.env;
  const browser = await chromium.launch({executablePath: MEDIA_CHROME || undefined, headless: true});
  try {
    const desktop = await browser.newPage({viewport: {width: 1366, height: 920}});
    await desktop.goto(POST_ORIGIN + '/post-studio?production=' + POST_PRODUCTION);
    await desktop.getByLabel('访问凭据').fill(POST_EDITOR);
    await desktop.getByRole('button', {name: '连接', exact: true}).click();
    await desktop.locator('#post-source option[value="' + POST_SOURCE + '"]').waitFor({state: 'attached'});
    await desktop.getByLabel('已固定来源').selectOption(POST_SOURCE);
    await desktop.locator('#post-transcript option', {hasText: 'zh r2'}).waitFor({state: 'attached'});
    await desktop.getByLabel('编辑版本').selectOption({label: 'zh r2'});
    await desktop.getByLabel('对照版本').selectOption({label: 'en r1'});
    await desktop.getByLabel('搜索逐字稿').fill('直播工作室');
    await desktop.getByText('en · Welcome to the studio', {exact: true}).waitFor();
    await desktop.waitForFunction(() => document.querySelector('#post-source-player').readyState >= 1);
    await desktop.getByRole('button', {name: '跳转 23.000 秒'}).click();
    await desktop.waitForFunction(() => Math.abs(document.querySelector('#post-source-player').currentTime - 23) < .1);
    await desktop.getByLabel('选择句子 1').check();
    await desktop.getByRole('button', {name: '用选中的句子设置入出点'}).click();
    assert.equal(await desktop.getByLabel('剪辑入点（毫秒）').inputValue(), '23000');

    const mobile = await browser.newPage({viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true});
    await mobile.goto(POST_ORIGIN + '/watch/' + POST_CLIP);
    const subtitles = mobile.getByLabel('字幕语言');
    await subtitles.selectOption('zh');
    await mobile.waitForFunction(() => [...document.querySelector('#watch-player').textTracks]
      .some(track => track.language === 'zh' && track.mode === 'showing' && track.cues?.[0]?.startTime === 3));
    await subtitles.selectOption('en');
    await mobile.waitForFunction(() => [...document.querySelector('#watch-player').textTracks]
      .some(track => track.language === 'en' && track.mode === 'showing' && track.cues?.[0]?.endTime === 6));
    await mobile.waitForFunction(() => Math.abs(document.querySelector('#watch-player').duration - 12) < .05);
    assert.equal(await mobile.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
    if (MEDIA_STREAM_TEST_POST_EVIDENCE) {
      await desktop.screenshot({path: path.join(MEDIA_STREAM_TEST_POST_EVIDENCE, 'desktop-post.png'), fullPage: true});
      await mobile.screenshot({path: path.join(MEDIA_STREAM_TEST_POST_EVIDENCE, 'mobile-clip.png'), fullPage: true});
    }
    await mobile.goto(POST_ORIGIN + '/watch/' + POST_REPLAY);
    await mobile.getByLabel('播放凭据').fill(POST_VIEWER);
    await mobile.getByRole('button', {name: '验证播放权限'}).click();
    await mobile.waitForFunction(() => Math.abs(document.querySelector('#watch-player').duration - 90) < .1);
    const result = {desktop_width: 1366, matched_phrase_time_seconds: 23, mobile_width: 390,
      public_clip_seconds: 12, subtitle_languages: ['zh', 'en'], restricted_original_seconds: 90};
    if (MEDIA_STREAM_TEST_POST_EVIDENCE) {
      fs.writeFileSync(path.join(MEDIA_STREAM_TEST_POST_EVIDENCE, 'browser.json'), JSON.stringify(result, null, 2));
    }
    console.log(JSON.stringify(result));
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });

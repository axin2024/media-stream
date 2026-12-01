const fs = require('node:fs');
const path = require('node:path');
const assert = require('node:assert/strict');
const { chromium } = require(process.env.MEDIA_LINEAR_PLAYWRIGHT || 'playwright');

async function run() {
  const fixture = JSON.parse(fs.readFileSync(0, 'utf8'));
  const evidence = process.env.MEDIA_LINEAR_EVIDENCE;
  const browser = await chromium.launch({executablePath: process.env.MEDIA_LINEAR_CHROME, headless: true});
  async function open(route, width, token) {
    const page = await browser.newPage({viewport: {width, height: 900}});
    await page.goto(fixture.origin + route);
    await page.locator('[name=token]').fill(token);
    await page.getByRole('button', {name: '连接频道'}).click();
    await page.locator('#workspace').waitFor();
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
    return page;
  }
  try {
    const editor = await open('/linear-studio', 1440, fixture.editor);
    const calendar = editor.locator('#calendar');
    await calendar.locator('[name=starts]').fill(fixture.starts);
    await calendar.locator('[name=ends]').fill(new Date(Date.parse(fixture.starts) + 10000).toISOString());
    await editor.getByRole('button', {name:'添加节目档'}).click();
    await editor.locator('.slot select').selectOption(fixture.programme);
    await editor.getByRole('button', {name:'保存并检查档期'}).click();
    await editor.getByText('档期已保存', {exact:true}).waitFor();
    const draft = await editor.locator('#calendars').inputValue();
    assert(draft && draft !== fixture.physical);
    await editor.locator('#calendars').selectOption(fixture.physical);
    await editor.waitForFunction(() => document.querySelectorAll('#actual li').length === 50);
    if(evidence) await editor.screenshot({path:path.join(evidence,'desktop-calendar.png')});
    const viewer = await open('/guide',390,fixture.viewer);
    await viewer.locator('#timezone [name=zone]').fill('America/New_York');
    await viewer.getByRole('button', {name:'刷新节目单'}).click();
    const slot = viewer.locator('#entries li').filter({hasText: 'news-60'}).filter({hasText:fixture.physical});
    await slot.getByRole('button', {name:'追看'}).click();
    await viewer.locator('video').waitFor();
    await viewer.locator('video').evaluate(async v => {v.muted=true;await v.play();});
    await viewer.waitForFunction(() => document.querySelector('video').currentTime > 0.5);
    await viewer.locator('#language').selectOption('zh');
    await viewer.waitForFunction(() => document.querySelector('video').textTracks[0]?.cues?.length > 0);
    const playback = await viewer.locator('video').evaluate(v => ({width:v.videoWidth,duration:v.duration,
      currentTime:v.currentTime,firstCue:v.textTracks[0].cues[0].startTime}));
    assert(playback.width > 0 && Math.abs(playback.duration - 60) < 1 && playback.firstCue===3);
    if(evidence) await viewer.screenshot({path:path.join(evidence,'mobile-catchup.png')});
    console.log(JSON.stringify({desktopWidth:1440,phoneWidth:390,receipts:50,draft,playback}));
  } finally { await browser.close(); }
}
run().catch(error=>{console.error(error);process.exitCode=1;});

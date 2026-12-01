'use strict';

const post = id => document.getElementById('post-' + id);
const productionID = new URLSearchParams(location.search).get('production') || '';
const productionPath = '/api/productions/' + encodeURIComponent(productionID);
const session = {token: '', role: '', model: '', source: null, transcript: null, comparison: null, cues: [], transcripts: [], selected: new Set()};
const sourcePath = () => '/api/post/sources/' + session.source.id;
const labels = {queued: '等待', running: '处理中', failed: '失败', ready: '就绪', review: '待审核',
  published: '已发布', superseded: '已替换', withdrawn: '已撤回', clip: '短片', replay: '完整回放', transcribe: '转写'};
const msLabel = ms => (ms / 1000).toFixed(3) + ' 秒';

async function call(path, options = {}) {
  const headers = new Headers(options.headers);
  headers.set('Authorization', 'Bearer ' + session.token);
  let body = options.body;
  if (body && !(body instanceof Blob)) {
    headers.set('Content-Type', 'application/json');
    body = JSON.stringify(body);
  }
  const response = await fetch(path, {...options, body, headers});
  if (response.status === 204) return null;
  const data = await response.json();
  if (!response.ok) {
    const detail = data.gaps?.map(gap => msLabel(gap.from_ms) + '–' + msLabel(gap.to_ms)).join('，');
    throw new Error(detail ? '录制缺口 ' + detail : data.message || data.code);
  }
  return data;
}

function postAction(id, event, action) {
  post(id).addEventListener(event, async e => {
    if (event === 'submit') e.preventDefault();
    try {
      await action(e);
    } catch (error) {
      post('status').textContent = error.message;
    }
  });
}

function textNode(tag, text) {
  const element = document.createElement(tag);
  element.textContent = text;
  return element;
}

function actionButton(label, action) {
  const button = textNode('button', label);
  button.type = 'button';
  button.className = 'secondary';
  button.onclick = () => Promise.resolve().then(action).catch(error => {
    post('status').textContent = error.message;
  });
  return button;
}

function latestRevision(language) {
  return session.transcripts.find(item => item.language === language.toLowerCase())?.revision ?? 0;
}

async function loadSources(selected = '') {
  const result = await call(productionPath + '/post/sources');
  session.model = result.model_version;
  post('source').replaceChildren(new Option('选择来源', ''), ...result.sources.map(source =>
    new Option(source.track + ' · ' + source.sha256.slice(0, 12), source.id)));
  const id = selected || result.sources[0]?.id;
  post('source').value = id || '';
  await selectSource(id);
}

async function selectSource(id) {
  post('source-tools').hidden = true;
  postAttach(post('source-player'), null);
  postAttach(post('preview'), null);
  session.source = null;
  if (!id) {
    post('lineage').textContent = '选择视频档位和实播混音，固定可追溯的录制来源。';
    post('gaps').replaceChildren();
    return;
  }
  const source = await call('/api/post/sources/' + id);
  if (post('source').value !== id) return;
  Object.assign(session, {source, transcript: null, comparison: null, cues: [], selected: new Set(), transcripts: []});
  post('lineage').textContent = '录制 ' + source.recording_id + ' r' + source.recording_revision + ' · 实播单 r' +
    source.asrun_revision + ' · ' + source.track + ' · ' + source.audio_track + ' · ' + msLabel(source.duration_ms) + ' · SHA-256 ' + source.sha256;
  post('gaps').replaceChildren(...source.gaps.map(gap => textNode('li', '录制缺口 ' + msLabel(gap.from_ms) + '–' + msLabel(gap.to_ms))));
  postAttach(post('source-player'), '/media/post-source/' + id + '/index.m3u8', () => {
    post('status').textContent = '无法读取实播录像。';
  });
  post('transcribe').hidden = !session.model;
  for (const form of [post('export'), post('transcribe')]) {
    form.elements.from.value = 0;
    form.elements.to.value = Math.min(source.duration_ms, 1800000);
    form.elements.to.max = source.duration_ms;
  }
  post('source-tools').hidden = false;
  await Promise.all([loadTranscripts(), refreshJobs()]);
}

async function loadTranscripts(version = '') {
  const source = session.source;
  if (!source) return;
  const list = await call(sourcePath() + '/transcripts');
  if (source !== session.source) return;
  session.transcripts = list;
  const captionLabel = item => item.language + ' r' + item.revision + (item.review_notes.length ? ' · 待核对' : '');
  for (const select of [post('transcript'), post('compare')]) {
    const current = select.value;
    select.replaceChildren(new Option('选择字幕版本', ''), ...list.map(item => new Option(captionLabel(item), item.id)));
    select.value = list.some(item => item.id === current) ? current : '';
  }
  const field = post('caption-pick');
  const prior = new Map([...field.querySelectorAll('select')].map(select => [select.name, select.value]));
  field.replaceChildren(textNode('legend', '随片字幕版本'));
  const languages = new Set(list.map(item => item.language));
  for (const language of languages) {
    const label = textNode('label', language);
    const select = document.createElement('select');
    select.name = language;
    select.setAttribute('aria-label', '随片字幕 ' + language);
    const versions = list.filter(item => item.language === language && !item.review_notes.length);
    select.replaceChildren(new Option('不添加', ''), ...versions.map(item => new Option(captionLabel(item), item.id)));
    if (versions.some(item => item.id === prior.get(language))) select.value = prior.get(language);
    label.append(select);
    field.append(label);
  }
  if (version) post('transcript').value = version;
  await Promise.all([selectTranscript(false), selectTranscript(true)]);
}

async function selectTranscript(compare) {
  const select = post(compare ? 'compare' : 'transcript');
  const version = select.value;
  const source = session.source;
  const item = version ? await call(sourcePath() + '/transcripts/' + version) : null;
  if (source !== session.source || version !== select.value) return;
  if (compare) {
    session.comparison = item;
  } else {
    session.transcript = item;
    session.cues = item?.cues ?? [];
    session.selected.clear();
    post('review-resolved').checked = false;
  }
  renderCues();
}

function seek(ms) {
  const player = post('source-player');
  player.pause();
  player.currentTime = ms / 1000;
  player.scrollIntoView({block: 'nearest'});
}

function cueNumber(cue, name, label) {
  const input = document.createElement('input');
  input.type = 'number';
  input.min = 0;
  input.step = 1;
  input.value = cue[name];
  input.setAttribute('aria-label', label);
  input.oninput = () => { cue[name] = input.valueAsNumber; };
  return input;
}

function renderCues() {
  const query = post('search').value.trim().toLowerCase();
  const comparison = session.comparison?.cues || [];
  const notes = session.transcript?.review_notes ?? [];
  post('review-label').hidden = !notes.length;
  post('review-note').textContent = notes.length ? '待核对 ' +
    notes.map(gap => msLabel(gap.from_ms) + '–' + msLabel(gap.to_ms)).join('，') : '';
  post('save').disabled = post('add').disabled = !session.transcript;
  post('cues').replaceChildren(...session.cues.flatMap((cue, index) => {
    const start = comparison.findIndex(other => other.end_ms > cue.start_ms);
    const parallel = [];
    for (let i = start; i >= 0 && i < comparison.length && comparison[i].start_ms < cue.end_ms; i++) parallel.push(comparison[i].text);
    if (query && !cue.text.toLowerCase().includes(query) && !parallel.join(' ').toLowerCase().includes(query)) return [];
    const row = document.createElement('div');
    row.className = 'post-cue';
    const check = document.createElement('input');
    check.type = 'checkbox';
    check.checked = session.selected.has(cue);
    check.setAttribute('aria-label', '选择句子 ' + (index + 1));
    check.onchange = () => { if (check.checked) session.selected.add(cue); else session.selected.delete(cue); };
    const text = document.createElement('textarea');
    text.value = cue.text;
    text.rows = 2;
    text.setAttribute('aria-label', '字幕正文 ' + (index + 1));
    text.oninput = () => { cue.text = text.value; };
    const jump = actionButton('跳转 ' + msLabel(cue.start_ms), () => seek(cue.start_ms));
    const remove = actionButton('删除', () => {
      session.selected.delete(cue);
      session.cues.splice(index, 1);
      renderCues();
    });
    const actions = document.createElement('div');
    actions.append(jump, remove);
    row.append(check, cueNumber(cue, 'start_ms', '字幕入点 ' + (index + 1)),
      cueNumber(cue, 'end_ms', '字幕出点 ' + (index + 1)), text, actions);
    if (parallel.length) row.append(textNode('p', session.comparison.language + ' · ' + parallel.join(' / ')));
    return [row];
  }));
}

async function refreshJobs() {
  const source = session.source;
  if (!source) return;
  const path = sourcePath();
  const [jobs, releases] = await Promise.all([call(path + '/jobs'), call(path + '/releases')]);
  if (source !== session.source) return;
  const picked = post('release').elements.job.value;
  const exports = jobs.filter(job => job.state === 'ready' && job.kind !== 'transcribe');
  post('release').elements.job.replaceChildren(...exports.map(job => new Option(labels[job.kind] + ' · ' + job.id, job.id)));
  if (exports.some(job => job.id === picked)) post('release').elements.job.value = picked;
  post('jobs').replaceChildren(...jobs.map(job => {
    const item = textNode('li', labels[job.kind] + ' · ' + labels[job.state] + ' · ' + msLabel(job.from_ms) + '–' +
      msLabel(job.to_ms) + ' · ' + job.id + (job.failure ? ' · ' + job.failure : ''));
    if (job.state === 'failed') item.append(actionButton('续办原作业', async () => {
      await call(path + '/jobs/' + job.id + '/retry', {method: 'POST'});
      await refreshJobs();
    }));
    if (job.state === 'ready' && job.kind !== 'transcribe') item.append(actionButton('预览成片', () => previewJob(source, job.id)));
    if (job.transcript_id) item.append(actionButton('打开转写结果', () => loadTranscripts(job.transcript_id)));
    return item;
  }));
  post('releases').replaceChildren(...releases.map(release => {
    const item = textNode('li', release.edition + ' r' + release.revision + ' · ' +
      (release.scope === 'public' ? '公开' : '受限') + ' · ' + labels[release.state]);
    if (release.state === 'review') item.append(actionButton('审核预览', () => previewJob(source, release.job_id)));
    const review = action => async () => {
      await call(path + '/releases/' + release.id + '/' + action, {method: 'POST', body: {revision: release.revision}});
      await refreshJobs();
    };
    if (session.role === 'owner' && release.state === 'review') item.append(actionButton('批准并发布', review('publish')));
    if (release.state === 'published') {
      const anchor = textNode('a', '打开播放页');
      anchor.href = '/watch/' + release.id;
      item.append(anchor);
      const schedule = textNode('a', '登记到节目库');
      schedule.href = '/linear-studio?release=' + encodeURIComponent(release.id);
      item.append(' · ', schedule);
    }
    if (session.role === 'owner' && ['review', 'published', 'superseded'].includes(release.state)) item.append(actionButton('撤回', review('withdraw')));
    return item;
  }));
}

async function previewJob(source, job) {
  const path = '/media/post-preview/' + source.id + '/' + job + '/';
  const manifest = await call(path + 'manifest.json');
  if (source !== session.source) return;
  postAttach(post('preview'), path + manifest.media, () => { post('status').textContent = '成片暂时无法播放。'; });
  postTracks(post('preview'), post('preview-lang'), manifest.tracks, path);
  post('preview').scrollIntoView({block: 'nearest'});
}

postAction('login', 'submit', async event => {
  if (!/^[a-zA-Z0-9_-]{1,64}$/.test(productionID)) throw new Error('从已结束节目实播详情打开播后工作区。');
  session.token = event.target.elements.token.value.trim();
  event.target.reset();
  const [actor, production] = await Promise.all([call('/api/me'), call(productionPath)]);
  session.role = actor.role;
  if (!['owner', 'editor'].includes(actor.role) || production.state !== 'sealed') throw new Error('需要已封存节目的播后编辑权限。');
  const stream = await call('/api/sessions/' + production.program_output);
  const tracks = stream.preset === 'low-bandwidth' ? ['240p', '360p'] : ['720p', '360p'];
  post('pin').elements.track.replaceChildren(...tracks.map(track => new Option(track, track)));
  await call('/api/playback-cookie', {method: 'POST'});
  post('title').textContent = production.title;
  post('workspace').hidden = false;
  post('status').textContent = '已连接 · ' + actor.name;
  await loadSources();
});

postAction('pin', 'submit', async event => {
  const form = event.target.elements;
  const source = await call(productionPath + '/post/sources', {method: 'POST', body: {track: form.track.value, audio_track: form.audio.value}});
  await loadSources(source.id);
});
postAction('source', 'change', e => selectSource(e.target.value));
postAction('transcript', 'change', () => selectTranscript(false));
postAction('compare', 'change', () => selectTranscript(true));
postAction('search', 'input', renderCues);
postAction('import', 'submit', async event => {
  const form = event.target.elements;
  const language = form.language.value.trim();
  const query = new URLSearchParams({language, expected_revision: latestRevision(language)});
  const item = await call(sourcePath() + '/import?' + query, {method: 'POST', body: form.file.files[0]});
  form.file.value = '';
  await loadTranscripts(item.id);
});
postAction('transcribe', 'submit', async event => {
  const form = event.target.elements;
  const language = form.language.value.trim();
  await call(sourcePath() + '/jobs', {method: 'POST', body: {kind: 'transcribe', from_ms: form.from.valueAsNumber,
    to_ms: form.to.valueAsNumber, language, model_version: session.model, expected_revision: latestRevision(language)}});
  await refreshJobs();
});
postAction('save', 'click', async () => {
  const item = await call(sourcePath() + '/transcripts', {method: 'POST', body: {language: session.transcript.language,
    expected_revision: session.transcript.revision, cues: session.cues, resolve_review: post('review-resolved').checked}});
  await loadTranscripts(item.id);
});
postAction('add', 'click', () => {
  const from = session.cues.at(-1)?.end_ms ?? 0;
  session.cues.push({start_ms: from, end_ms: Math.min(from + 1000, session.source.duration_ms), text: ''});
  post('search').value = '';
  renderCues();
  post('cues').lastElementChild?.querySelector('textarea').focus();
});
postAction('suggest', 'click', () => {
  const selected = [...session.selected];
  if (!selected.length) throw new Error('请先选择至少一句字幕。');
  post('export').elements.from.value = Math.floor(Math.min(...selected.map(cue => cue.start_ms)) / 40) * 40;
  post('export').elements.to.value = Math.ceil(Math.max(...selected.map(cue => cue.end_ms)) / 40) * 40;
});
postAction('first', 'click', () => seek(post('export').elements.from.valueAsNumber));
postAction('last', 'click', () => seek(Math.max(0, post('export').elements.to.valueAsNumber - 40)));
postAction('export', 'submit', async event => {
  const {kind, from, to} = event.target.elements;
  const replay = kind.value === 'replay';
  const transcripts = [...post('caption-pick').querySelectorAll('select')].map(select => select.value).filter(Boolean);
  await call(sourcePath() + '/jobs', {method: 'POST', body: {kind: kind.value,
    from_ms: replay ? 0 : from.valueAsNumber, to_ms: replay ? session.source.duration_ms : to.valueAsNumber, transcripts}});
  await refreshJobs();
});
postAction('refresh', 'click', refreshJobs);
postAction('release', 'submit', async event => {
  const form = event.target.elements;
  await call(sourcePath() + '/releases', {method: 'POST', body: {job_id: form.job.value, edition: form.edition.value, scope: form.scope.value}});
  await refreshJobs();
});

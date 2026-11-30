'use strict';

const watch = id => document.getElementById('watch-' + id);
const watchID = location.pathname.split('/').at(-1);
const watchPath = '/media/post/' + encodeURIComponent(watchID) + '/';

async function loadWatch() {
  const response = await fetch(watchPath + 'manifest.json');
  if (!response.ok) {
    const restricted = response.status === 403;
    watch('auth').hidden = !restricted;
    watch('player').hidden = true;
    watch('status').textContent = restricted ? '此版本需要有权播放的凭据。' : '此版本已撤回、尚未发布或暂时不可用。';
    return;
  }
  const manifest = await response.json();
  watch('auth').hidden = true;
  watch('title').textContent = manifest.title;
  watch('status').textContent = manifest.kind === 'clip' ? '高光短片' : '完整回放';
  watch('player').hidden = false;
  const unavailable = () => { watch('status').textContent = '媒体暂时不可用或版本已撤回。'; };
  postAttach(watch('player'), watchPath + manifest.media, unavailable);
  postTracks(watch('player'), watch('subtitles'), manifest.tracks, watchPath);
  watch('language').hidden = manifest.tracks.length === 0;
}

watch('auth').addEventListener('submit', async event => {
  event.preventDefault();
  try {
    const response = await fetch('/api/playback-cookie', {method: 'POST',
      headers: {Authorization: 'Bearer ' + event.target.elements.token.value.trim()}});
    event.target.reset();
    if (!response.ok) throw new Error('凭据无效或缺少播放权限。');
    await loadWatch();
  } catch (error) {
    watch('status').textContent = error.message;
  }
});

loadWatch().catch(() => { watch('status').textContent = '暂时无法加载播放版本。'; });

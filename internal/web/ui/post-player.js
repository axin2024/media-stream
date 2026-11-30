'use strict';

const postPlayers = new WeakMap();
function postAttach(video, url, onError) {
  postPlayers.get(video)?.destroy();
  postPlayers.delete(video);
  video.removeAttribute('src');
  video.replaceChildren();
  video.load();
  if (!url) return;
  video.onerror = onError;
  if (url.endsWith('.m3u8') && !video.canPlayType('application/vnd.apple.mpegurl') && window.Hls?.isSupported()) {
    const hls = new Hls();
    postPlayers.set(video, hls);
    hls.on(Hls.Events.ERROR, (_, detail) => { if (detail.fatal) onError(); });
    hls.loadSource(url);
    hls.attachMedia(video);
  } else {
    video.src = url;
  }
}

function postTracks(video, select, tracks, path) {
  select.replaceChildren(new Option('关闭', ''), ...tracks.map(t => new Option(t.language, t.language)));
  for (const item of tracks) {
    const track = document.createElement('track');
    track.kind = 'subtitles';
    track.srclang = item.language;
    track.label = item.language;
    track.src = path + item.file;
    video.append(track);
  }
  select.onchange = () => {
    for (const track of video.textTracks) {
      track.mode = track.language === select.value ? 'showing' : 'disabled';
    }
  };
}

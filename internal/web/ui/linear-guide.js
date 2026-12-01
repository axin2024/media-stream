'use strict';
const states={now:'正在播出',next:'接下来',catchup:'可追看',scheduled:'已排档'};
async function watch(entry) {
  const path='/media/linear/'+encodeURIComponent(entry.schedule)+'/';
  const root=entry.state==='catchup'?path+'slot/'+entry.slot+'/':path;
  const information=await api(root+'guide.json');
  el('watch-title').textContent=entry.title; el('watch').hidden=false;
  postAttach(el('video'),root+'index.m3u8',()=>notify('播放器无法取得媒体，请刷新节目单后重试'));
  postTracks(el('video'),el('language'),(information.languages||[]).map(language=>({language,file:encodeURIComponent(language)+'.vtt'})),root);
}
async function guide() {
  const entries=await api(channelPath+'/guide?zone='+encodeURIComponent(el('timezone').elements.zone.value));
  el('entries').replaceChildren(...(entries?.length?entries.map(e=>{
    const li=row(e.local_time+' · '+e.title+' · '+(states[e.state]||e.state)+' · '+e.schedule+' ');
    if(e.state==='next') { const b=action(e.reserved?'已预约':'预约',async()=>{await api('/api/linear/'+encodeURIComponent(e.schedule)+'/reservations/'+e.slot,'POST');await guide();});b.disabled=e.reserved;li.append(b); }
    if(e.state==='now'||e.state==='catchup') li.append(action(e.state==='now'?'观看直播':'追看',()=>watch(e)));
    return li;
  }):[row('当前地区暂无已批准的节目')]));
}
connect(guide);bind(el('timezone'),'submit',guide);

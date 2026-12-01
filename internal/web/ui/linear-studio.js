'use strict';
let programmes = [], current = null, preview = null, requestKey = crypto.randomUUID();
const calForm = el('calendar');
const linkedRelease = new URLSearchParams(location.search).get('release');
if (linkedRelease) {
  el('register').elements.release.value = linkedRelease;
  el('register').closest('details').open = true;
}
const issues = {gap:'空档',overlap:'档位重叠',past_end:'超出时段',channel_conflict:'频道冲突',rights_window:'节目权利不足',filler_rights:'垫片权利不足',channel_window:'频道不可用'};
const kind = {programme:'排定节目',scheduled:'排定节目',interrupt:'插播',filler:'垫片'};
const seconds = ms => (ms/1000) + ' 秒';
const path = () => channelPath + '/schedules/' + encodeURIComponent(current.id);
function choices(select, empty) {
  select.replaceChildren(new Option(empty || '选择节目',''), ...programmes.map(p=>new Option(p.title+' · '+seconds(p.duration_ms)+' · r'+p.release_revision,p.id)));
}
function addSlot(slot={}) {
  const box = document.createElement('div'), pm = document.createElement('select'), start = document.createElement('input');
  box.className = 'slot'; choices(pm); pm.required = start.required = true;
  pm.value = slot.programme_id || ''; start.value = slot.starts || calForm.elements.starts.value;
  box.append(field('节目',pm),field('开始时间（含时区）',start),action('移除',()=>box.remove())); el('slots').append(box);
}
function showCalendar(c) {
  current = c; preview = null; el('confirm').disabled = true; el('preview').textContent = '';
  requestKey = c?.request_key || crypto.randomUUID();
  calForm.elements.zone.value = c?.time_zone || 'Asia/Shanghai';
  for (const k of ['starts','ends','filler']) calForm.elements[k].value = c?.[k] || '';
  el('slots').replaceChildren(); for(const s of c?.slots || []) addSlot(s);
  const results=(c?.issues || []).map(v=>row((issues[v.kind] || v.kind)+' · '+v.at+' · '+seconds(v.duration_ms)+(v.blocks_approval?' · 阻止批准':' · 可切垫片')));
  el('issues').replaceChildren(...(results.length?results:[row(c?'未发现排档冲突':'保存草稿后检查时段')]));
  el('approve').disabled = !c || c.status!=='draft' || Boolean(c.issues?.some(x=>x.blocks_approval));
  el('details').textContent = c ? c.id+' · '+c.status+' · r'+c.revision : '请选择已保存的档期';
}
async function report() {
  const id = el('calendars').value;
  const r = id ? await api(channelPath+'/schedules/'+encodeURIComponent(id)) : {};
  showCalendar(r.calendar || null);
  el('actual').replaceChildren(...((r.actual?.length?r.actual.map(x=>row('#'+x.sequence+' '+x.title+' · '+(kind[x.kind]||x.kind)+' · '+x.emitted+' · 源 '+seconds(x.source_ms)+' · r'+x.release_revision+' · '+x.node)):[row('尚无实播分片')])));
  el('makeups').replaceChildren(...(r.makeups?.length?r.makeups.map(x=>{
    const li = row('第 '+(x.slot+1)+' 档 ');
    if(x.future_schedule) li.append(action('打开补播档期',()=>reload(x.future_schedule)));
    else li.append(action('排入未来档期',async()=>{const m=await api(path()+'/makeup','POST',{slot:x.slot,starts:iso(el('makeup-start').value)});await reload(m.schedule);}));
    return li;
  }):[row('暂无缺播任务')]));
}
async function reload(id='') {
  programmes = await api(channelPath+'/programmes') || [];
  const calendars = await api(channelPath+'/schedules') || [];
  el('library').replaceChildren(...(programmes.length?programmes.map(p=>row(p.title+' · '+seconds(p.duration_ms)+' · r'+p.release_revision+' · '+p.audio_track+' · '+(p.languages||[]).join('/')+' · '+p.id)):[row('尚未登记节目')]));
  choices(el('filler'),'无垫片'); choices(el('announcement'));
  el('calendars').replaceChildren(new Option('新建档期',''),...calendars.map(c=>new Option(c.starts+' · '+c.status+' · '+c.id,c.id)));
  el('calendars').value=id; await report();
}
connect(()=>reload());
bind(el('register'),'submit',async()=>{
  const d = Object.fromEntries(new FormData(el('register')));
  const p = await api(channelPath+'/programmes','POST',{request_key:crypto.randomUUID(),release_id:d.release,title:d.title,regions:d.regions.split(',').map(x=>x.trim().toUpperCase()),rights_from:iso(d.from),rights_until:iso(d.until),replay_hours:Number(d.hours)});
  await reload(current?.id); notify('已登记 '+p.title+' · '+p.id);
});
bind(el('region'),'submit',async()=>{const d=new FormData(el('region'));await api('/api/linear/regions/'+encodeURIComponent(d.get('viewer')),'PUT',{region:d.get('region').toUpperCase()});notify('已保存地区');});
bind(el('calendars'),'change',report); bind(el('reload'),'click',()=>reload(el('calendars').value));
bind(el('add'),'click',()=>addSlot());
bind(calForm,'submit',async()=>{
  const d = Object.fromEntries(new FormData(calForm));
  const data={request_key:requestKey,time_zone:d.zone,starts:iso(d.starts),ends:iso(d.ends),filler:d.filler,slots:[...el('slots').children].map(n=>({programme_id:n.querySelector('select').value,starts:iso(n.querySelector('input').value)})),revision:current?.revision || 0};
  const c=await api(current?path():channelPath+'/schedules',current?'PUT':'POST',data); await reload(c.id); notify('档期已保存');
});
bind(el('approve'),'click',async()=>{await api(path()+'/approve','POST',{revision:current.revision}); await reload(current.id); notify('档期已批准');});
bind(el('interrupt'),'submit',async()=>{
  if(!current) throw Error('请先选择正在播出的档期');
  const d=new FormData(el('interrupt')); preview=await api(path()+'/interrupt','POST',{programme_id:d.get('programme'),return_policy:d.get('policy')});
  el('preview').textContent='切入 '+preview.cut_at+' · 原节目 '+seconds(preview.original_ms)+' · 返回 '+preview.return_at;
  el('confirm').disabled=false;
});
bind(el('confirm'),'click',async()=>{await api(path()+'/interrupt','POST',{preview_id:preview.id});el('confirm').disabled=true;notify('插播已确认');});

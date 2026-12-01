'use strict';
const el = id => document.getElementById(id);
let bearer = '', channelPath = '';
function notify(message) { el('notice').textContent = message; }
async function api(path, method = 'GET', payload) {
  const headers = {Authorization: 'Bearer ' + bearer};
  if (payload !== undefined) headers['Content-Type'] = 'application/json';
  const response = await fetch(path, {method, headers, body: JSON.stringify(payload)});
  if (response.status === 204) return;
  const result = await response.json();
  if (!response.ok) throw Error(result.message || result.code || String(response.status));
  return result;
}
function bind(node, event, work) {
  node.addEventListener(event, async e => {
    if (event === 'submit') e.preventDefault();
    try { await work(e); } catch (error) { notify(error.message); }
  });
}
function row(content) { const li = document.createElement('li'); li.textContent = content; return li; }
function action(label, work) { const b = document.createElement('button'); b.type = 'button'; b.textContent = label; bind(b,'click',work); return b; }
function field(name, input) { const l = document.createElement('label'); l.append(name,input); return l; }
function iso(value) {
  if (!/(Z|[+-]\d\d:\d\d)$/i.test(value) || Number.isNaN(Date.parse(value))) throw Error('请填写带时区的日期和时间');
  return new Date(value).toISOString();
}
function connect(load) {
  bind(el('connect'),'submit',async () => {
    const values = new FormData(el('connect'));
    el('workspace').hidden = true;
    bearer = values.get('token').trim();
    channelPath = '/api/channels/' + encodeURIComponent(values.get('channel').trim()) + '/linear';
    await api('/api/playback-cookie','POST');
    await load();
    el('workspace').hidden = false;
    notify('已连接频道');
  });
}

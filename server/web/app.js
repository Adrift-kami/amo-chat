'use strict';

const $ = (s) => document.querySelector(s);
const el = (tag, cls, txt) => {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (txt !== undefined) n.textContent = txt;
  return n;
};

const S = {
  token: localStorage.getItem('amo_token') || '',
  me: null,
  rooms: [],
  users: [],
  online: new Set(),
  cur: 0,
  msgs: {},          // roomId -> Message[]
  ws: null,
  retry: 0,
  typingTimer: 0,
  filter: '',
};

/* ---------------- 工具 ---------------- */

function toast(msg) {
  const t = $('#toast');
  t.textContent = msg;
  t.classList.add('show');
  clearTimeout(toast._t);
  toast._t = setTimeout(() => t.classList.remove('show'), 2200);
}

function initial(name) {
  return (name || '?').trim().slice(0, 1).toUpperCase();
}

function makeAvatar(u, extra = '') {
  const d = el('div', 'avatar ' + extra);
  if (u && u.avatar) {
    const img = el('img');
    img.src = u.avatar;
    d.appendChild(img);
  } else {
    d.textContent = initial(u && u.nickname);
  }
  d.style.background = hueOf(u && u.id);
  return d;
}

function hueOf(id) {
  const h = ((id || 1) * 137) % 360;
  return `linear-gradient(145deg,hsl(${h} 24% 26%),hsl(${(h + 40) % 360} 22% 36%))`;
}

function fmtTime(ts) {
  const d = new Date(ts * 1000);
  const now = new Date();
  const sameDay = d.toDateString() === now.toDateString();
  const hm = `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`;
  if (sameDay) return hm;
  const y = new Date(now);
  y.setDate(now.getDate() - 1);
  if (d.toDateString() === y.toDateString()) return '昨天 ' + hm;
  if (d.getFullYear() === now.getFullYear()) return `${d.getMonth() + 1}/${d.getDate()} ${hm}`;
  return `${d.getFullYear()}/${d.getMonth() + 1}/${d.getDate()}`;
}

function dayKey(ts) {
  const d = new Date(ts * 1000);
  return `${d.getFullYear()}-${d.getMonth() + 1}-${d.getDate()}`;
}

function dayLabel(ts) {
  const d = new Date(ts * 1000);
  const now = new Date();
  if (d.toDateString() === now.toDateString()) return '今天';
  const y = new Date(now);
  y.setDate(now.getDate() - 1);
  if (d.toDateString() === y.toDateString()) return '昨天';
  return `${d.getMonth() + 1} 月 ${d.getDate()} 日`;
}

function escapeHtml(s) {
  return String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}

/* ---------------- API ---------------- */

async function api(path, opts = {}) {
  const headers = Object.assign({}, opts.headers || {});
  if (S.token) headers.Authorization = 'Bearer ' + S.token;
  let body = opts.body;
  if (body && !(body instanceof FormData)) {
    headers['Content-Type'] = 'application/json';
    body = JSON.stringify(body);
  }
  const r = await fetch(path, { method: opts.method || 'GET', headers, body });
  const text = await r.text();
  let j = {};
  try { j = text ? JSON.parse(text) : {}; } catch (e) { j = { error: text.slice(0, 120) }; }
  if (!r.ok) {
    const err = new Error(j.error || 'HTTP ' + r.status);
    err.status = r.status;
    throw err;
  }
  return j;
}

/* ---------------- 登录 ---------------- */

function showAuth() {
  $('#app').classList.add('hidden');
  $('#auth').classList.remove('hidden');
}

function showApp() {
  $('#auth').classList.add('hidden');
  $('#app').classList.remove('hidden');
}

document.querySelectorAll('.tab').forEach((t) => {
  t.onclick = () => {
    document.querySelectorAll('.tab').forEach((x) => x.classList.toggle('active', x === t));
    $('#formLogin').classList.toggle('hidden', t.dataset.tab !== 'login');
    $('#formRegister').classList.toggle('hidden', t.dataset.tab !== 'register');
    $('#authErr').textContent = '';
  };
});

$('#formLogin').onsubmit = async (e) => {
  e.preventDefault();
  const btn = e.target.querySelector('button');
  btn.disabled = true;
  try {
    const d = await api('/api/login', {
      method: 'POST',
      body: { username: $('#liUser').value.trim(), password: $('#liPass').value },
    });
    await afterLogin(d);
  } catch (err) {
    $('#authErr').textContent = err.message;
  } finally {
    btn.disabled = false;
  }
};

$('#formRegister').onsubmit = async (e) => {
  e.preventDefault();
  const btn = e.target.querySelector('button');
  btn.disabled = true;
  try {
    const d = await api('/api/register', {
      method: 'POST',
      body: {
        code: $('#rgCode').value.trim(),
        username: $('#rgUser').value.trim(),
        nickname: $('#rgNick').value.trim(),
        password: $('#rgPass').value,
      },
    });
    await afterLogin(d);
  } catch (err) {
    $('#authErr').textContent = err.message;
  } finally {
    btn.disabled = false;
  }
};

async function afterLogin(d) {
  S.token = d.token;
  localStorage.setItem('amo_token', d.token);
  const me = await api('/api/me');
  enter(me);
}

/* ---------------- 启动 ---------------- */

(async function boot() {
  if (!S.token) { showAuth(); return; }
  try {
    const d = await api('/api/me');
    enter(d);
  } catch (e) {
    S.token = '';
    localStorage.removeItem('amo_token');
    showAuth();
  }
})();

function enter(d) {
  S.me = d.user;
  S.rooms = d.rooms || [];
  S.users = d.users || [];
  $('#myName').textContent = S.me.nickname;
  const av = $('#myAvatar');
  const nv = makeAvatar(S.me);
  nv.id = 'myAvatar';
  av.replaceWith(nv);
  showApp();
  renderRooms();
  connectWS();
}

/* ---------------- WebSocket ---------------- */

function setNet(state, text) {
  const dot = $('#netDot');
  dot.className = 'dot' + (state === 'on' ? ' on' : state === 'off' ? ' off' : '');
  $('#netStatus').textContent = text;
  $('#myStatus').textContent = text;
}

function connectWS() {
  if (!S.token) return;
  const proto = location.protocol === 'https:' ? 'wss' : 'ws';
  const ws = new WebSocket(`${proto}://${location.host}/ws?token=${encodeURIComponent(S.token)}`);
  S.ws = ws;
  ws.onopen = () => { S.retry = 0; setNet('on', '已连接'); };
  ws.onclose = () => {
    if (S.ws !== ws) return;
    setNet('off', '已断开，重连中…');
    const wait = Math.min(6000, 700 * Math.pow(1.5, ++S.retry));
    setTimeout(() => { if (S.ws === ws) connectWS(); }, wait);
  };
  ws.onerror = () => {};
  ws.onmessage = (e) => {
    let d;
    try { d = JSON.parse(e.data); } catch (err) { return; }
    handleEvent(d);
  };
}

function wsSend(obj) {
  if (S.ws && S.ws.readyState === 1) S.ws.send(JSON.stringify(obj));
}

function handleEvent(d) {
  switch (d.t) {
    case 'hello':
      S.me = d.user;
      S.rooms = d.rooms || [];
      S.online = new Set(d.online || []);
      renderRooms();
      updateChatHead();
      break;
    case 'msg':
      onIncoming(d.m);
      break;
    case 'presence':
      if (d.online) S.online.add(d.user); else S.online.delete(d.user);
      renderRooms();
      updateChatHead();
      break;
    case 'typing':
      if (d.room === S.cur) showTyping(d.nick);
      break;
    case 'room_new':
      refreshRooms();
      if (d.kind === 'dm' && d.peer_id) toast('新的私聊');
      break;
  }
}

let typingTO = 0;
function showTyping(nick) {
  const t = $('#typing');
  t.textContent = `${nick} 正在输入…`;
  clearTimeout(typingTO);
  typingTO = setTimeout(() => { t.textContent = ''; }, 3200);
}

/* ---------------- 消息 ---------------- */

function onIncoming(m) {
  const list = S.msgs[m.room] || (S.msgs[m.room] = []);
  if (m.temp) {
    const i = list.findIndex((x) => x.temp === m.temp);
    if (i >= 0) { list[i] = m; if (m.room === S.cur) rerenderMsgs(); return; }
  }
  if (list.some((x) => x.id === m.id && x.id !== 0)) return;
  const atBottom = isAtBottom();
  list.push(m);
  bumpRoomPreview(m);
  if (m.room === S.cur) {
    if (m.user !== S.me.id) markRead(m.id);
    appendMsgDom(m);
    if (atBottom || m.user === S.me.id) scrollBottom();
    else if (m.user !== S.me.id) S.pending = (S.pending || 0) + 1;
    updateJump();
  }
  renderRooms();
}

function bumpRoomPreview(m) {
  const r = S.rooms.find((x) => x.id === m.room);
  if (!r) return;
  r.last_body = m.kind === 'image' ? '[图片]' : m.body;
  r.last_kind = m.kind;
  r.last_ts = m.ts;
  if (m.room !== S.cur && m.user !== S.me.id) r.unread = (r.unread || 0) + 1;
}

async function refreshRooms() {
  try {
    const d = await api('/api/rooms');
    S.rooms = d.rooms || [];
    renderRooms();
  } catch (e) { /* ignore */ }
}

function isAtBottom() {
  const ml = $('#msgList');
  return ml.scrollHeight - ml.scrollTop - ml.clientHeight < 90;
}

function scrollBottom() {
  const ml = $('#msgList');
  requestAnimationFrame(() => { ml.scrollTop = ml.scrollHeight; });
}

function markRead(id) {
  if (!id) return;
  wsSend({ t: 'read', room: S.cur, id });
  const r = S.rooms.find((x) => x.id === S.cur);
  if (r) { r.unread = 0; renderRooms(); }
}

/* ---------------- 渲染 ---------------- */

function renderRooms() {
  const box = $('#roomList');
  box.innerHTML = '';
  const q = S.filter.trim().toLowerCase();
  const list = S.rooms
    .slice()
    .sort((a, b) => (b.last_ts || 0) - (a.last_ts || 0));

  if (!list.length) {
    const e = el('div', 'empty', '还没有会话\n点右上角 ＋ 找人聊天');
    box.appendChild(e);
    return;
  }

  for (const r of list) {
    const name = r.kind === 'dm' ? (r.peer_nick || r.name) : r.name;
    const preview = r.last_kind === 'image' ? '[图片]' : (r.last_body || '');
    if (q && !(name || '').toLowerCase().includes(q) && !(preview || '').toLowerCase().includes(q)) continue;

    const row = el('div', 'room' + (r.id === S.cur ? ' active' : ''));
    row.onclick = () => openRoom(r.id);

    const u = r.kind === 'dm'
      ? { id: r.peer_id || r.id, nickname: name, avatar: r.peer_avatar }
      : { id: r.id, nickname: name, avatar: '' };
    const av = makeAvatar(u);
    if (r.kind === 'dm' && S.online.has(r.peer_id)) {
      av.style.boxShadow = '0 0 0 2px var(--accent)';
    }
    row.appendChild(av);

    const main = el('div', 'room-main');
    const top = el('div', 'room-top');
    top.appendChild(el('div', 'room-name', name || '(无名)'));
    top.appendChild(el('div', 'room-time', r.last_ts ? fmtTime(r.last_ts) : ''));
    main.appendChild(top);
    const last = el('div', 'room-last', preview || (r.kind === 'group' ? '群聊' : '还没有消息'));
    main.appendChild(last);
    row.appendChild(main);

    if (r.unread > 0) row.appendChild(el('div', 'badge', r.unread > 99 ? '99+' : String(r.unread)));
    box.appendChild(row);
  }
}

function setChatSub(text, online) {
  const s = $('#chatSub');
  s.textContent = '';
  if (online !== undefined) s.appendChild(el('span', 'sdot' + (online ? ' on' : '')));
  s.appendChild(document.createTextNode(text));
}

function updateChatHead() {
  const r = S.rooms.find((x) => x.id === S.cur);
  const hole = $('#chatAvatar');
  if (!r) {
    if (hole) hole.classList.add('hidden');
    return;
  }
  const name = r.kind === 'dm' ? (r.peer_nick || r.name) : r.name;
  $('#chatName').textContent = name;
  const av = makeAvatar({
    id: r.kind === 'dm' ? (r.peer_id || r.id) : r.id,
    nickname: name,
    avatar: r.kind === 'dm' ? r.peer_avatar : '',
  }, 'head-av');
  const old = $('#chatAvatar');
  if (old) { av.id = 'chatAvatar'; av.classList.remove('hidden'); old.replaceWith(av); }
  if (r.kind === 'dm') {
    const on = S.online.has(r.peer_id);
    setChatSub(on ? '在线' : '离线', on);
  } else {
    const ids = (r.members || []).map((m) => m.id);
    const onlineN = ids.filter((i) => S.online.has(i)).length;
    if (ids.length) setChatSub(`${ids.length} 人 · ${onlineN} 在线`);
    else setChatSub('群聊');
  }
}

async function openRoom(id) {
  S.cur = id;
  hideMention();
  if (!$('#lightbox').classList.contains('hidden')) closeLightbox();
  document.body.classList.add('chat-open');
  $('#typing').textContent = '';
  renderRooms();
  updateChatHead();
  const r = S.rooms.find((x) => x.id === id);
  if (r) { r.unread = 0; renderRooms(); }
  $('#msgList').innerHTML = '';
  if (!S.msgs[id]) {
    try {
      const d = await api(`/api/messages?room=${id}&limit=50`);
      S.msgs[id] = d.messages || [];
    } catch (e) {
      toast(e.message);
      return;
    }
  }
  rerenderMsgs();
  S.pending = 0;
  scrollBottom();
  updateJump();
  const list = S.msgs[id];
  if (list && list.length) markRead(list[list.length - 1].id);
}

function roomMembers(room) {
  const r = S.rooms.find((x) => x.id === room);
  if (r && r.members && r.members.length) return r.members;
  return S.users;
}

function nickSet(room) {
  return new Set(roomMembers(room).map((u) => u.nickname).filter(Boolean));
}

function mentionsMe(text) {
  return !!S.me && typeof text === 'string' && text.indexOf('@' + S.me.nickname) >= 0;
}

/* 把 @昵称 渲染成高亮块，其余走纯文本，不拼 HTML */
function fillBubble(b, text, room) {
  const names = nickSet(room);
  const parts = String(text).split(/(@[^\s@]{1,20})/g);
  for (const p of parts) {
    if (!p) continue;
    if (p.charCodeAt(0) === 64 && names.has(p.slice(1))) {
      const s = el('span', 'mention', p);
      if (S.me && p.slice(1) === S.me.nickname) s.classList.add('self');
      b.appendChild(s);
    } else {
      b.appendChild(document.createTextNode(p));
    }
  }
}

function msgNode(m, prev, animate) {
  const mine = m.user === S.me.id;
  const wrap = el('div', 'msg' + (mine ? ' me' : ''));
  if (prev && prev.user === m.user && (m.ts - prev.ts) < 300) wrap.classList.add('same');
  if (animate) wrap.classList.add('animate');
  wrap.dataset.id = m.id || m.temp;

  if (!mine) wrap.appendChild(makeAvatar({ id: m.user, nickname: m.nick, avatar: m.avatar }, 'sm'));

  const w = el('div', 'msg-wrap');
  const meta = el('div', 'msg-meta');
  const room = S.rooms.find((r) => r.id === m.room);
  const isDm = room && room.kind === 'dm';
  meta.textContent = (mine || isDm) ? fmtTime(m.ts) : `${m.nick || '?'} · ${fmtTime(m.ts)}`;
  w.appendChild(meta);

  const b = el('div', 'bubble' + (m.kind === 'image' ? ' img' : ''));
  if (m.kind === 'image') {
    const img = el('img');
    img.src = m.body;
    img.loading = 'lazy';
    img.onclick = () => openLightbox(m.room, m.body);
    b.appendChild(img);
  } else {
    fillBubble(b, m.body, m.room);
    if (!mine && mentionsMe(m.body)) b.classList.add('has-me');
  }
  w.appendChild(b);
  wrap.appendChild(w);
  return wrap;
}

function rerenderMsgs() {
  const box = $('#msgList');
  box.innerHTML = '';
  const list = S.msgs[S.cur] || [];
  let lastDay = '';
  let prev = null;
  for (const m of list) {
    const dk = dayKey(m.ts);
    if (dk !== lastDay) {
      lastDay = dk;
      box.appendChild(el('div', 'day-sep', dayLabel(m.ts)));
      prev = null;
    }
    box.appendChild(msgNode(m, prev, false));
    prev = m;
  }
  updateJump();
}

function appendMsgDom(m) {
  const box = $('#msgList');
  const list = S.msgs[S.cur] || [];
  const prev = list.length >= 2 ? list[list.length - 2] : null;
  const last = box.lastElementChild;
  if (prev && dayKey(prev.ts) !== dayKey(m.ts)) {
    box.appendChild(el('div', 'day-sep', dayLabel(m.ts)));
  } else if (!last) {
    box.appendChild(el('div', 'day-sep', dayLabel(m.ts)));
  }
  box.appendChild(msgNode(m, prev, true));
}

/* ---------------- 发送 ---------------- */

const input = $('#input');

function autosize() {
  input.style.height = 'auto';
  input.style.height = Math.min(132, input.scrollHeight) + 'px';
}
input.addEventListener('input', () => {
  autosize();
  $('#btnSend').disabled = !input.value.trim();
  if (S.cur) wsSend({ t: 'typing', room: S.cur });
  checkMention();
});
input.addEventListener('keydown', (e) => {
  const popOpen = !$('#mentionPop').classList.contains('hidden');
  if (popOpen && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) {
    e.preventDefault();
    mpIdx = (mpIdx + (e.key === 'ArrowDown' ? 1 : mpList.length - 1)) % mpList.length;
    showMention();
    return;
  }
  if (popOpen && !e.isComposing && (e.key === 'Enter' || e.key === 'Tab')) {
    e.preventDefault();
    insertMention();
    return;
  }
  if (popOpen && e.key === 'Escape') { hideMention(); return; }
  if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
    e.preventDefault();
    doSend();
  }
});
input.addEventListener('blur', () => setTimeout(hideMention, 140));
input.addEventListener('click', checkMention);
$('#btnSend').onclick = doSend;

function doSend() {
  const text = input.value.trim();
  if (!text || !S.cur) return;
  const room = S.cur;
  const temp = 't' + Date.now().toString(36) + Math.random().toString(36).slice(2, 6);
  const m = {
    id: 0, room, user: S.me.id, kind: 'text', body: text,
    ts: Math.floor(Date.now() / 1000), nick: S.me.nickname, avatar: S.me.avatar, temp,
  };
  (S.msgs[room] = S.msgs[room] || []).push(m);
  appendMsgDom(m);
  scrollBottom();
  bumpRoomPreview(m);
  renderRooms();
  wsSend({ t: 'send', room, kind: 'text', body: text, temp });
  input.value = '';
  autosize();
  hideMention();
  $('#btnSend').disabled = true;
}

/* 图片 */
$('#btnImg').onclick = () => $('#file').click();
$('#file').onchange = async (e) => {
  const f = e.target.files && e.target.files[0];
  e.target.value = '';
  if (!f || !S.cur) return;
  if (f.size > 12 * 1024 * 1024) { toast('图片超过 12MB'); return; }
  const fd = new FormData();
  fd.append('file', f);
  toast('上传中…');
  try {
    const d = await api('/api/upload', { method: 'POST', body: fd });
    const room = S.cur;
    const temp = 't' + Date.now().toString(36);
    const m = {
      id: 0, room, user: S.me.id, kind: 'image', body: d.url,
      ts: Math.floor(Date.now() / 1000), nick: S.me.nickname, avatar: S.me.avatar, temp,
    };
    (S.msgs[room] = S.msgs[room] || []).push(m);
    appendMsgDom(m);
    scrollBottom();
    bumpRoomPreview(m);
    renderRooms();
    wsSend({ t: 'send', room, kind: 'image', body: d.url, temp });
  } catch (err) {
    toast(err.message);
  }
};

/* ---------------- 面板 ---------------- */

function openSheet(title, body) {
  $('#sheetTitle').textContent = title;
  const b = $('#sheetBody');
  b.innerHTML = '';
  b.appendChild(body);
  $('#sheet').classList.remove('hidden');
}
$('#sheetClose').onclick = () => $('#sheet').classList.add('hidden');
$('#sheet').onclick = (e) => { if (e.target.id === 'sheet') $('#sheet').classList.add('hidden'); };

$('#btnNew').onclick = () => {
  const body = el('div');
  const others = S.users.filter((u) => u.id !== S.me.id);
  if (!others.length) {
    body.appendChild(el('div', 'empty', '还没有别人注册\n把邀请码发给他'));
  }
  for (const u of others) {
    const row = el('div', 'pick');
    row.appendChild(makeAvatar(u, 'sm'));
    const info = el('div', 'pick-info');
    info.appendChild(el('div', 'pick-name', u.nickname));
    info.appendChild(el('div', 'sub', '@' + u.username));
    row.appendChild(info);
    const dot = el('div', 'online' + (S.online.has(u.id) ? ' on' : ''));
    row.appendChild(dot);
    row.onclick = async () => {
      try {
        const d = await api('/api/rooms/dm', { method: 'POST', body: { user_id: u.id } });
        $('#sheet').classList.add('hidden');
        await refreshRooms();
        openRoom(d.room_id);
      } catch (e) { toast(e.message); }
    };
    body.appendChild(row);
  }
  const actions = el('div', 'sheet-actions');
  const g = el('button', 'ghost', '建立一个群聊');
  g.onclick = openGroupSheet;
  actions.appendChild(g);
  body.appendChild(actions);
  openSheet('发起聊天', body);
};

function openGroupSheet() {
  const body = el('div');
  const field = el('div', 'field');
  field.appendChild(el('div', '', '群名称'));
  const nameInput = document.createElement('input');
  nameInput.placeholder = '比如：夜猫子';
  field.appendChild(nameInput);
  body.appendChild(field);

  const chosen = new Set();
  const others = S.users.filter((u) => u.id !== S.me.id);
  for (const u of others) {
    const row = el('div', 'pick');
    const ck = el('div', 'check');
    row.appendChild(ck);
    row.appendChild(makeAvatar(u, 'sm'));
    const info = el('div', 'pick-info');
    info.appendChild(el('div', 'pick-name', u.nickname));
    row.appendChild(info);
    row.onclick = () => {
      if (chosen.has(u.id)) { chosen.delete(u.id); ck.classList.remove('on'); ck.textContent = ''; }
      else { chosen.add(u.id); ck.classList.add('on'); ck.textContent = '✓'; }
    };
    body.appendChild(row);
  }

  const actions = el('div', 'sheet-actions');
  const ok = el('button', 'ghost', '建群');
  ok.style.borderColor = 'rgba(45,212,191,.45)';
  ok.onclick = async () => {
    const name = nameInput.value.trim();
    if (!name) { toast('起个群名'); return; }
    try {
      const d = await api('/api/rooms/group', { method: 'POST', body: { name, members: [...chosen] } });
      $('#sheet').classList.add('hidden');
      await refreshRooms();
      openRoom(d.room_id);
    } catch (e) { toast(e.message); }
  };
  actions.appendChild(ok);
  body.appendChild(actions);
  openSheet('建立群聊', body);
}

$('#btnMembers').onclick = async () => {
  if (!S.cur) return;
  const r = S.rooms.find((x) => x.id === S.cur);
  if (!r) return;
  const body = el('div');
  let members = r.members || [];
  if (!members.length) {
    // 从用户列表推断：私聊就是两个人
    members = S.users.filter((u) => u.id === S.me.id || (r.kind === 'dm' && u.id === r.peer_id));
  }
  if (!members.length) body.appendChild(el('div', 'empty', '没有成员信息'));
  for (const u of members) {
    const row = el('div', 'pick');
    row.appendChild(makeAvatar(u, 'sm'));
    const info = el('div', 'pick-info');
    info.appendChild(el('div', 'pick-name', u.nickname + (u.id === S.me.id ? '（我）' : '')));
    info.appendChild(el('div', 'sub', '@' + u.username));
    row.appendChild(info);
    row.appendChild(el('div', 'online' + (S.online.has(u.id) ? ' on' : '')));
    body.appendChild(row);
  }
  openSheet(r.kind === 'dm' ? '聊天对象' : '群成员', body);
};

$('#btnBack').onclick = () => {
  document.body.classList.remove('chat-open');
  S.cur = 0;
  renderRooms();
};

$('#search').oninput = (e) => { S.filter = e.target.value; renderRooms(); };

$('#btnLogout').onclick = async () => {
  try { await api('/api/logout', { method: 'POST' }); } catch (e) {}
  localStorage.removeItem('amo_token');
  S.token = '';
  if (S.ws) { S.ws.onclose = null; S.ws.close(); }
  location.reload();
};

/* ---------------- 回到底部 / 新消息提示 ---------------- */

function updateJump() {
  const j = $('#jump');
  if (!j) return;
  if (isAtBottom()) { j.classList.add('hidden'); S.pending = 0; return; }
  j.classList.remove('hidden');
  $('#jumpTxt').textContent = S.pending ? `${S.pending} 条新消息` : '回到最新';
}
$('#jump').onclick = () => { S.pending = 0; scrollBottom(); updateJump(); };
$('#msgList').addEventListener('scroll', updateJump, { passive: true });
window.addEventListener('resize', updateJump);

/* ---------------- @ 选人浮层 ---------------- */

let mpList = [], mpIdx = 0, mpAt = -1;

function hideMention() {
  mpAt = -1; mpList = [];
  $('#mentionPop').classList.add('hidden');
}

function showMention() {
  const pop = $('#mentionPop');
  pop.innerHTML = '';
  mpList.forEach((u, i) => {
    const row = el('div', 'mp-row' + (i === mpIdx ? ' on' : ''));
    row.appendChild(makeAvatar(u, 'sm'));
    row.appendChild(el('div', 'mp-name', u.nickname));
    row.appendChild(el('div', 'online' + (S.online.has(u.id) ? ' on' : '')));
    row.onmousedown = (e) => { e.preventDefault(); insertMention(i); };
    pop.appendChild(row);
  });
  pop.classList.remove('hidden');
  const r = input.getBoundingClientRect();
  const h = Math.min(pop.scrollHeight, 248);
  pop.style.left = Math.round(Math.min(r.left, window.innerWidth - 276)) + 'px';
  pop.style.top = Math.round(Math.max(8, r.top - h - 8)) + 'px';
}

function checkMention() {
  const room = S.rooms.find((x) => x.id === S.cur);
  if (!room || room.kind !== 'group') { hideMention(); return; }
  const pos = input.selectionStart;
  const m = input.value.slice(0, pos).match(/(^|[\s，。、；：！？,.;:!?~()（）\[\]【】])@([^\s@]{0,12})$/);
  if (!m) { hideMention(); return; }
  const q = m[2].toLowerCase();
  const list = roomMembers(S.cur).filter((u) => u.id !== S.me.id && (!q || u.nickname.toLowerCase().includes(q)));
  if (!list.length) { hideMention(); return; }
  const same = mpList.length === list.length && mpList.every((u, i) => u.id === list[i].id);
  if (!same) mpIdx = 0;
  mpList = list;
  mpAt = pos - m[2].length - 1;
  if (mpIdx >= mpList.length) mpIdx = 0;
  showMention();
}

function insertMention(i) {
  const u = mpList[i === undefined ? mpIdx : i];
  if (!u || mpAt < 0) { hideMention(); return; }
  const pos = input.selectionStart;
  const before = input.value.slice(0, mpAt);
  const after = input.value.slice(pos);
  const ins = '@' + u.nickname + ' ';
  input.value = before + ins + after;
  const caret = before.length + ins.length;
  input.focus();
  try { input.setSelectionRange(caret, caret); } catch (e) {}
  hideMention();
  autosize();
  $('#btnSend').disabled = !input.value.trim();
}

/* ---------------- 图片查看器 ---------------- */

let lbList = [], lbIndex = 0;

function openLightbox(room, src) {
  lbList = (S.msgs[room] || []).filter((m) => m.kind === 'image').map((m) => m.body);
  if (!lbList.length) lbList = [src];
  lbIndex = Math.max(0, lbList.indexOf(src));
  paintLightbox();
  $('#lightbox').classList.remove('hidden');
}

function paintLightbox() {
  if (!lbList.length) return;
  if (lbIndex < 0) lbIndex = lbList.length - 1;
  if (lbIndex >= lbList.length) lbIndex = 0;
  const src = lbList[lbIndex];
  $('#lbImg').src = src;
  $('#lbOrig').href = src;
  $('#lbCount').textContent = lbList.length > 1 ? `${lbIndex + 1} / ${lbList.length}` : '';
  const one = lbList.length <= 1;
  $('#lbPrev').classList.toggle('hidden', one);
  $('#lbNext').classList.toggle('hidden', one);
}

function closeLightbox() {
  $('#lightbox').classList.add('hidden');
  $('#lbImg').removeAttribute('src');
}

$('#lbClose').onclick = closeLightbox;
$('#lbPrev').onclick = (e) => { e.stopPropagation(); lbIndex--; paintLightbox(); };
$('#lbNext').onclick = (e) => { e.stopPropagation(); lbIndex++; paintLightbox(); };
$('#lightbox').onclick = (e) => { if (e.target.id === 'lightbox') closeLightbox(); };
document.addEventListener('keydown', (e) => {
  if ($('#lightbox').classList.contains('hidden')) return;
  if (e.key === 'Escape') closeLightbox();
  else if (e.key === 'ArrowLeft') { lbIndex--; paintLightbox(); }
  else if (e.key === 'ArrowRight') { lbIndex++; paintLightbox(); }
});

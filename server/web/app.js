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
  loaded: {},        // roomId -> true 表示历史消息已经拉过
  everConnected: false,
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
    case 'hello': {
      S.me = d.user;
      S.rooms = d.rooms || [];
      S.online = new Set(d.online || []);
      renderRooms();
      updateChatHead();
      const reconnected = S.everConnected;
      S.everConnected = true;
      if (reconnected) catchUp();
      break;
    }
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
    if (m.user !== S.me.id && atBottom) markRead(m.room, m.id);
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

/* 断线重连后，把每个已加载会话在断线期间漏掉的消息补回来 */
async function catchUp() {
  for (const key of Object.keys(S.loaded)) {
    const room = Number(key);
    const list = S.msgs[room] || [];
    let last = 0;
    for (const m of list) if (m.id > last) last = m.id;
    if (!last) continue;
    try {
      const d = await api(`/api/messages?room=${room}&after=${last}`);
      const got = d.messages || [];
      if (!got.length) continue;
      S.msgs[room] = mergeMsgs(list, got);
      if (room === S.cur) { rerenderMsgs(); scrollBottom(); }
      renderRooms();
    } catch (e) { /* 单房间失败不影响其他房间 */ }
  }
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

function markRead(room, id) {
  if (!room || !id) return;
  wsSend({ t: 'read', room, id });
  const r = S.rooms.find((x) => x.id === room);
  if (r) { r.unread = 0; renderRooms(); }
}

/* 合并历史消息与已收到的消息：按 id（临时消息按 temp）去重，服务端版本优先 */
function mergeMsgs(a, b) {
  const m = new Map();
  for (const x of a) m.set(x.id || x.temp, x);
  for (const x of b) {
    const k = x.id || x.temp;
    const old = m.get(k);
    if (!old || (!old.id && x.id)) m.set(k, x);
  }
  return [...m.values()].sort(
    (x, y) => (x.id || Number.MAX_SAFE_INTEGER) - (y.id || Number.MAX_SAFE_INTEGER));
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
  if (!S.loaded[id]) {
    try {
      const d = await api(`/api/messages?room=${id}&limit=50`);
      if (S.cur !== id) return; // 等请求期间用户已经切到别的会话
      S.msgs[id] = mergeMsgs(S.msgs[id] || [], d.messages || []);
      S.loaded[id] = true;
    } catch (e) {
      if (S.cur === id) toast(e.message);
      return;
    }
  }
  if (S.cur !== id) return;
  rerenderMsgs();
  S.pending = 0;
  scrollBottom();
  updateJump();
  const list = S.msgs[id];
  if (list && list.length) markRead(id, list[list.length - 1].id);
}

function roomMembers(room) {
  const r = S.rooms.find((x) => x.id === room);
  if (r && r.members && r.members.length) return r.members;
  return S.users;
}

function nickSet(room) {
  return new Set(roomMembers(room).map((u) => u.nickname).filter(Boolean));
}

const RE_WORD = /[\p{L}\p{N}_@]/u;

function escapeRe(x) {
  return String(x).replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

function mentionsMe(text) {
  if (!S.me || typeof text !== 'string' || !S.me.nickname) return false;
  const re = new RegExp('(^|[^\\p{L}\\p{N}_@])@' + escapeRe(S.me.nickname) + '(?![\\p{L}\\p{N}_@])', 'u');
  return re.test(text);
}

/* 把 @昵称 渲染成高亮块，其余走纯文本，不拼 HTML。
   用最长昵称匹配（昵称里可能有空格），并要求 @ 前面是词边界、
   昵称后面不是字母数字——这样 @张三 不会吃掉 @张三丰。 */
function fillBubble(b, text, room) {
  const names = [...nickSet(room)].sort((a, c) => c.length - a.length);
  const str = String(text);
  let buf = '';
  const flush = () => {
    if (buf) { b.appendChild(document.createTextNode(buf)); buf = ''; }
  };
  let i = 0;
  while (i < str.length) {
    if (str[i] === '@') {
      const prev = i > 0 ? str[i - 1] : '';
      if (!prev || !RE_WORD.test(prev)) {
        const hit = names.find((n) => str.startsWith(n, i + 1) && !RE_WORD.test(str[i + 1 + n.length] || ''));
        if (hit) {
          flush();
          const sp = el('span', 'mention', '@' + hit);
          if (S.me && hit === S.me.nickname) sp.classList.add('self');
          b.appendChild(sp);
          i += 1 + hit.length;
          continue;
        }
      }
    }
    buf += str[i++];
  }
  flush();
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
  if (!S.ws || S.ws.readyState !== 1) {
    toast('还没连上服务器，这条没发出去');
    return; // 输入框内容保留，连上后再按发送
  }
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
  const roomAtPick = S.cur; // 上传要时间，别传到用户后来切换的会话
  const fd = new FormData();
  fd.append('file', f);
  toast('上传中…');
  try {
    const d = await api('/api/upload', { method: 'POST', body: fd });
    const room = roomAtPick;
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
  if (!u) { hideMention(); return; }
  const pos = input.selectionStart;
  // 重新定位这句话里最后一个 @，别用可能已经过期的 mpAt（方向键会移动光标）
  const mm = input.value.slice(0, pos).match(/(^|[\s，。、；：！？,.;:!?~()（）\[\]【】])@([^\s@]{0,12})$/);
  if (!mm) { hideMention(); return; }
  const at = pos - mm[2].length - 1;
  const before = input.value.slice(0, at);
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

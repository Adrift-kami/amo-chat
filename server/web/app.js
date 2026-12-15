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
  tab: 'msg',         // 底部导航当前 tab：msg | moments
  loaded: {},        // roomId -> true 表示历史消息已经拉过
  everConnected: false,
  pinBottom: true,   // 是否"贴着底部"（软键盘弹出时要跟着顶上去）
  autoScroll: false, // 正在由代码自己滚动：这段期间的 scroll 事件不算"用户翻走了"
  replyTo: 0,        // 正在引用的消息 id
  editing: 0,        // 正在编辑的消息 id
  recording: false,   // 正在录音（语音条）
  threadView: null,   // 话题面板开着时的 {room, root, rootMsg, msgs}
  agents: [],        // 我自己建的 AI（只有我能看到）
  friends: [],       // 我的好友
  requests: [],      // 别人申请加我的
  meAdmin: false,    // 我是不是管理员
  sheetKind: '',     // 当前面板种类（好友变化时要重画）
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
  if (u && u.role === 'agent') {
    d.classList.add('agent-av');
    d.textContent = '🤖';
    d.style.background = '#e3f7ed';
    return d;
  }
  if (u && u.avatar) {
    const img = el('img');
    img.src = u.avatar;
    d.appendChild(img);
  } else {
    d.textContent = initial(u && u.nickname);
  }
  d.style.background = hueOf(u && u.id);
  d.style.color = hueInk(u && u.id);
  return d;
}

/* 这个人的 id 是不是 AI（我自己的在 S.agents，群成员里可能出现别人的） */
function isAgentId(id) {
  if (!id) return false;
  return S.agents.some((a) => a.id === id) || S.users.some((u) => u.id === id && u.role === 'agent');
}

/* 名字旁边的小 AI 标签 */
function aiTag(extra) {
  return el('span', 'tag ai' + (extra ? ' ' + extra : ''), 'AI');
}

function hueOf(id) {
  const h = ((id || 1) * 137) % 360;
  // 浅色底 + 同色系深字（v0.47 浅色主题）
  return `linear-gradient(145deg,hsl(${h} 46% 87%),hsl(${(h + 40) % 360} 42% 81%))`;
}
function hueInk(id) {
  const h = ((id || 1) * 137) % 360;
  return `hsl(${h} 42% 30%)`;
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

// 公开配置：单文件上限等。失败就用默认值，不能因为它挡住登录。
async function loadConfig() {
  try {
    const c = await api('/api/config');
    if (c && c.max_file_mb > 0) {
      MAX_UPLOAD_MB = c.max_file_mb;
      S.cfg = c;
      const hint = document.getElementById('uploadHint');
      if (hint) hint.textContent = '单个文件最大 ' + MAX_UPLOAD_MB + 'MB';
      // 不开放注册：藏掉注册页签，留一句说明
      if (c.register === false) {
        const tab = document.getElementById('tabRegister');
        if (tab) tab.classList.add('hidden');
        const closed = document.getElementById('authClosed');
        if (closed) closed.classList.remove('hidden');
      }
    }
  } catch (e) { /* 用默认 50MB */ }
}

(async function boot() {
  // 登录页右下角显示"连的是哪台服务器"——排查"装了旧版 APK 连错地址"时一眼看出
  const hostEl = document.getElementById('authHost');
  if (hostEl) hostEl.textContent = '服务器 ' + location.host;
  await loadConfig();
  if (!S.token) { showAuth(); return; }
  // 只有服务端明确说"你没登录"(401) 才清 token；
  // 网络断一下、超时、服务没起来都不该把人踢下线。
  for (let attempt = 0; ; attempt++) {
    try {
      const d = await api('/api/me');
      enter(d);
      return;
    } catch (e) {
      if (e.status === 401) {
        S.token = '';
        localStorage.removeItem('amo_token');
        showAuth();
        return;
      }
      if (attempt >= 4) {
        // 注意：这里不能清 token。网络恢复后重新打开 App 就能自动回到会话。
        $('#authErr').textContent = '连不上服务器：' + (e.message || '网络错误') + '　确认手机和电脑在同一网络，重新打开 App 再试';
        showAuth();
        return;
      }
      await new Promise((r) => setTimeout(r, 600 * (attempt + 1)));
    }
  }
})();

function enter(d) {
  S.me = d.user;
  S.style = d.agent_style || 'simple';   // 我的 AI 回复风格：simple | technical
  // 对表：倒计时按服务端时间算（设备时间快了，本来还能点的卡会被提前禁用）
  S.skew = d.now ? (d.now - Math.floor(Date.now() / 1000)) : 0;
  // 从 localStorage 恢复登录时，cookie 可能早过期了 —— 附件和图片都要靠 cookie，
  // 这里用当前 token 重新种一次（失败也不影响使用，只是图片可能不显示）
  api('/api/session/cookie', { method: 'POST' }).catch(() => {});
  S.rooms = d.rooms || [];
  S.users = d.users || [];
  $('#myName').textContent = S.me.nickname;
  const av = $('#myAvatar');
  const nv = makeAvatar(S.me);
  nv.id = 'myAvatar';
  av.replaceWith(nv);
  showApp();
  refreshUsers();
  refreshFriends();
  refreshAgents();
  refreshMomentUnread();
  renderRooms();
  connectWS();
  setTimeout(handleDeepLink, 350);   // ?c=<房间>&m=<消息>：永久链接打开后定位到那条
}

/* 永久链接：?c=房间id&m=消息id → 打开房间并把那条滚到中间闪一下；消息不在最近 50 条里就拉 around 补 */
async function handleDeepLink() {
  const sp = new URLSearchParams(location.search);
  const c = parseInt(sp.get('c') || '0', 10);
  const m = parseInt(sp.get('m') || '0', 10);
  if (!c || !m) return;
  try { history.replaceState(null, '', location.pathname); } catch (e) {}
  await openLink(c, m);
}

async function openLink(roomId, msgId) {
  try {
    await openRoom(roomId);
  } catch (e) { toast('打不开这个会话'); return; }
  const list = S.msgs[roomId] || [];
  if (!list.some((x) => x.id === msgId)) {
    try {
      const d = await api('/api/messages?room=' + roomId + '&around=' + msgId);
      const got = d.messages || [];
      // 就用「围绕目标这一整段」当缓存：别和原来那 50 条拼，两段中间缺的那截会被看成连着的历史
      S.msgs[roomId] = got;
      S.loaded[roomId] = true;
      if (S.cur === roomId) rerenderMsgs();
    } catch (e) {}
  }
  setTimeout(() => jumpToMessage(msgId), 150);
}

function msgLink(m) {
  return location.origin + '/?c=' + m.room + '&m=' + m.id;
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
    case 'patch':
      onPatch(d.m);
      break;
    case 'send_fail':          // 服务端没收这条（比如选择卡已经被别人答了）
      dropOptimistic(d.temp);
      if (d.msg) toast(d.msg);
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
    case 'members_changed':
      refreshRooms();
      if (S.sheetKind === 'members' && !$('#sheet').classList.contains('hidden')) $('#btnMembers').click();
      break;
    case 'friends_changed':
      refreshFriends();
      refreshUsers();
      break;
    case 'moment':            // 有人发了/赞了/评论了动态（只推信号，不带内容）
      if (MP.open) syncMomentsTail();
      else if (d.act === 'post') refreshMomentUnread();
      break;
    case 'room_route':        // 群主改了「自主回复」开关：等房间列表刷完再重画群设置面板（不然会拿着旧值画）
      refreshRooms().then(() => {
        if (S.sheetKind === 'members' && !$('#sheet').classList.contains('hidden')) $('#btnMembers').click();
      });
      break;
    case 'room_meta':         // 有人改了群名/群描述/群选项：刷新房间信息，群设置面板开着就重画
      refreshRooms().then(() => {
        updateChatHead();
        if (S.sheetKind === 'members' && !$('#sheet').classList.contains('hidden')) $('#btnMembers').click();
      });
      break;
    case 'machine_notice':    // 我的电脑真的断了 / 真的回来了（服务端去过抖）
      toast('你的电脑「' + (d.name || '') + '」' + (d.online ? '上线了' : '离线了'));
      if (S.sheetKind === 'machines' && !$('#sheet').classList.contains('hidden')) drawMachinesSheet();
      break;
    case 'machine':           // 我的电脑上线/下线
      if (d.online) machinesPair = null;   // 配对码用掉了，别再显示
      if (S.sheetKind === 'machines' && !$('#sheet').classList.contains('hidden')) drawMachinesSheet();
      break;
    case 'kicked':            // 被移出群聊
      toast('你已被移出群「' + (d.name || '') + '」');
      // 消息缓存一起清掉：以后再被拉回这个群，要按新的 join_msg 重新拉，不能拿旧缓存绕过边界
      delete S.msgs[d.room];
      delete S.loaded[d.room];
      if (S.cur === d.room) {
        cancelRec();
        document.body.classList.remove('chat-open');
        S.cur = 0;
      }
      if (S.sheetKind === 'members' && !$('#sheet').classList.contains('hidden')) $('#sheet').classList.add('hidden');
      refreshRooms();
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

/* 服务端退了这条（send_fail，比如选择卡已经被别人答了）：把乐观渲染的那条拿走 */
function dropOptimistic(temp) {
  if (!temp) return;
  for (const rid in S.msgs) {
    const list = S.msgs[rid];
    const i = list.findIndex((x) => x.temp === temp);
    if (i < 0) continue;
    list.splice(i, 1);
    if (Number(rid) === S.cur) rerenderMsgs();
    return;
  }
}

function onIncoming(m) {
  if (m.thread_root > 0) return onThreadMsg(m);   // 话题回复不进主聊天流，见 onThreadMsg
  const list = S.msgs[m.room] || (S.msgs[m.room] = []);
  if (m.temp) {
    const i = list.findIndex((x) => x.temp === m.temp);
    if (i >= 0) { list[i] = m; if (m.room === S.cur) rerenderMsgs(); return; }
  }
  if (list.some((x) => x.id === m.id && x.id !== 0)) return;
  const atBottom = isAtBottom();
  list.push(m);
  // 不认识的会话（比如管理员刚给我开的私聊，room_new 还在路上）：
  // 不能就地丢掉预览，拉一次列表，预览和未读以服务端为准
  if (!S.rooms.some((r) => r.id === m.room)) {
    refreshRooms();
  } else {
    bumpRoomPreview(m);
  }
  if (m.room === S.cur) {
    if (m.user !== S.me.id && atBottom) markRead(m.room, m.id);
    appendMsgDom(m);
    if (atBottom || m.user === S.me.id) scrollBottom();
    else if (m.user !== S.me.id) S.pending = (S.pending || 0) + 1;
    updateJump();
  }
  renderRooms();
}

/* ---------------- 话题（threads，v0.61） ----------------
   根消息留在主聊天流里，回复带 thread_root=根id 不进主聊天流（服务端 latestMessages/messagesAfter 都过滤了）。
   根消息下面显示「💬 N 条回复」，点开面板看/回；面板就是 #sheet。 */

function threadRow(m) {
  const row = el('div', 'tmsg');
  const top = el('div', 'tmsg-top');
  top.appendChild(el('span', 'tmsg-nick', m.nick || '?'));
  top.appendChild(el('span', 'tmsg-time', fmtTime(m.ts)));
  row.appendChild(top);
  let body = m.body || '';
  if (m.revoked) body = '消息已撤回';
  else if (m.kind === 'image') body = '[图片]';
  else if (m.kind === 'file') body = '📎 ' + (m.file_name || '文件');
  else if (m.kind === 'voice') {
    const mj = parseMeta(m.meta) || {};
    const vj = mj.voice || {};
    body = '🎤 语音 ' + fmtVoiceMs(vj.ms || 0) + (vj.text ? '：' + vj.text : '');
  }
  const tb = el('div', 'tmsg-body');
  if (!m.revoked && m.kind === 'text') fillBubble(tb, body, m.room);
  else tb.textContent = body;
  row.appendChild(tb);
  return row;
}

function onThreadMsg(m) {
  const tv = S.threadView;
  if (tv && tv.room === m.room && tv.root === m.thread_root) {
    if (!tv.msgs.some((x) => x.id === m.id)) {
      tv.msgs.push(m);
      const c = $('#threadCount');
      if (c) c.textContent = '回复（' + tv.msgs.length + '）';
      // 面板开着时也要把主聊天流那个「N 条回复」徽标加上去（不然关掉面板数还是旧的）
      const root = (S.msgs[m.room] || []).find((x) => x.id === m.thread_root);
      if (root) {
        root.thread_count = (root.thread_count || 0) + 1;
        if (S.cur === m.room) rerenderMsgs();
      }
      const box = $('#threadMsgs');
      if (box) {
        const em = box.querySelector('.empty-sm');
        if (em) em.remove();
        box.appendChild(threadRow(m));
        const card = document.querySelector('#sheet .sheet-card');
        if (card) card.scrollTop = card.scrollHeight;
        const b = $('#sheetBody');
        if (b) b.scrollTop = b.scrollHeight;
      }
    }
    return;
  }
  const list = S.msgs[m.room] || [];
  const root = list.find((x) => x.id === m.thread_root);
  if (root) {
    root.thread_count = (root.thread_count || 0) + 1;
    if (S.cur === m.room) rerenderMsgs();
  }
}

async function openThread(rootMsg) {
  const room = rootMsg.room || S.cur;
  let d;
  try {
    d = await api('/api/messages?room=' + room + '&thread=' + rootMsg.id);
  } catch (e) { toast(e.message); return; }
  S.threadView = { room, root: rootMsg.id, rootMsg: d.root || rootMsg, msgs: d.messages || [], hasMore: !!d.has_more };
  drawThreadSheet();
}

function drawThreadSheet() {
  const tv = S.threadView;
  if (!tv) return;
  const body = el('div');
  const rootBox = el('div', 'thread-root');
  rootBox.appendChild(threadRow(tv.rootMsg));
  body.appendChild(rootBox);
  const cnt = el('div', 'sheet-sec', '回复（' + tv.msgs.length + '）');
  cnt.id = 'threadCount';
  body.appendChild(cnt);
  const box = el('div', 'thread-msgs');
  box.id = 'threadMsgs';
  tv.msgs.forEach((m) => box.appendChild(threadRow(m)));
  if (!tv.msgs.length) box.appendChild(el('div', 'empty-sm', '还没有人回复这个话题'));
  body.appendChild(box);
  if (tv.hasMore) {
    const more = el('div', 'sheet-actions');
    const mb = el('button', 'ghost', '加载更多回复');
    mb.onclick = async () => {
      const lastId = tv.msgs.length ? tv.msgs[tv.msgs.length - 1].id : 0;
      try {
        const d = await api('/api/messages?room=' + tv.room + '&thread=' + tv.root + '&after=' + lastId);
        tv.msgs = tv.msgs.concat(d.messages || []);
        tv.hasMore = !!d.has_more;
        drawThreadSheet();
        const b2 = $('#sheetBody'); if (b2) b2.scrollTop = b2.scrollHeight;
      } catch (e) { toast(e.message); }
    };
    more.appendChild(mb);
    body.appendChild(more);
  }
  const bar = el('div', 'thread-input');
  const inp = document.createElement('textarea');
  inp.rows = 1; inp.id = 'threadInput'; inp.className = 'thread-inp'; inp.placeholder = '在话题里回复…';
  inp.oninput = () => { inp.style.height = 'auto'; inp.style.height = Math.min(90, inp.scrollHeight) + 'px'; };
  const btn = el('button', 'ghost thread-send', '发送');
  const doSendThread = () => {
    const text = inp.value.trim();
    if (!text) return;
    if (!S.ws || S.ws.readyState !== 1) { toast('还没连上服务器'); return; }
    wsSend({ t: 'send', room: tv.room, kind: 'text', body: text, temp: 'tt' + Date.now().toString(36), thread: tv.root });
    inp.value = ''; inp.style.height = 'auto'; inp.focus();
  };
  btn.onclick = doSendThread;
  inp.onkeydown = (e) => { if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); doSendThread(); } };
  bar.appendChild(inp); bar.appendChild(btn);
  body.appendChild(bar);
  openSheet('话题', body);
  S.sheetKind = 'thread';
  setTimeout(() => {
    const b = $('#sheetBody');
    if (b) b.scrollTop = b.scrollHeight;
  }, 30);
}

function bumpRoomPreview(m) {
  const r = S.rooms.find((x) => x.id === m.room);
  if (!r) return;
  r.last_body = m.revoked ? '消息已撤回'
    : m.kind === 'image' ? '[图片]'
      : m.kind === 'file' ? '📎 ' + (m.file_name || '文件')
        : m.kind === 'voice' ? '[语音]'
          : m.body;
  r.last_kind = m.kind;
  if (m.kind === 'file') r.last_file = m.file_name || ''; else r.last_file = '';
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

// 合并同一时刻的多次刷新：正在拉的时候又被喊，就等它回来再补拉一次（最后那次才是新的）。
// 返回的 Promise 一定在「真正拿到最新列表」之后才 resolve —— 调用方（如群的自动应答开关）
// 要等它之后才重画界面，否则会拿着旧值画（codex 审出来的 P2）。
let roomsRefreshing = null;
async function refreshRooms() {
  if (roomsRefreshing) {
    await roomsRefreshing.catch(() => {});
    return refreshRooms();
  }
  const p = (async () => {
    try {
      const d = await api('/api/rooms');
      S.rooms = d.rooms || [];
      renderRooms();
      updateChatHead();  // 群成员变了，头部"3 人 · 1 在线"也要跟着变
    } catch (e) { /* ignore */ }
  })();
  roomsRefreshing = p;
  try {
    await p;
  } finally {
    if (roomsRefreshing === p) roomsRefreshing = null;
  }
}

function isAtBottom() {
  const ml = $('#msgList');
  return ml.scrollHeight - ml.scrollTop - ml.clientHeight < 90;
}

function scrollBottom() {
  const ml = $('#msgList');
  // 代码自己滚动期间不算用户翻走：否则图片加载把列表撑高的一瞬间，
  // scroll 事件会把 pinBottom 判成 false，后面所有"贴底"都会被跳过。
  S.autoScroll = true;
  requestAnimationFrame(() => {
    ml.scrollTop = ml.scrollHeight;
    setTimeout(() => { S.autoScroll = false; }, 120);
  });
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
  updateTabBadges();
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
    const preview = r.last_kind === 'image' ? '[图片]'
      : r.last_kind === 'file' ? '📎 ' + (r.last_file || r.last_body || '文件')
        : r.last_kind === 'voice' ? '[语音]'
          : mdPreview(r.last_body || '');
    if (q && !(name || '').toLowerCase().includes(q) && !(preview || '').toLowerCase().includes(q)) continue;

    const row = el('div', 'room' + (r.id === S.cur ? ' active' : ''));
    row.onclick = () => {
      if (Date.now() - roomMenuAt < 700) return;   // 长按刚弹过菜单，别又打开会话
      openRoom(r.id);
    };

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
    const rn = el('div', 'room-name');
    rn.appendChild(document.createTextNode(name || '(无名)'));
    if (r.kind === 'dm' && isAgentId(r.peer_id)) rn.appendChild(aiTag());
    top.appendChild(rn);
    bindRoomActions(row, r);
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
  const nm = $('#chatName');
  nm.textContent = '';
  nm.appendChild(el('span', 'cn', name));           // 名字单独一层，超长时省略号才生效
  if (r.kind === 'dm' && isAgentId(r.peer_id)) nm.appendChild(aiTag('hdr'));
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
  cancelRec();               // 录音中切会话：直接作废（含还在等权限的那次）
  if (S.threadView) { S.threadView = null; if (S.sheetKind === 'thread' && !$('#sheet').classList.contains('hidden')) closeSheet(); }
  S.cur = id;
  hideMention();
  clearCompose();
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
  S.pinBottom = true;
  scrollBottom();
  setTimeout(() => { if (S.cur === id && S.pinBottom) scrollBottom(); }, 260);
  setTimeout(() => { if (S.cur === id && S.pinBottom) scrollBottom(); }, 800);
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
  const s = new Set(roomMembers(room).map((u) => u.nickname).filter(Boolean));
  s.add('全体成员');   // 不是真人，但要让 @全体成员 跟 @某人 一样高亮
  return s;
}

const RE_WORD = /[\p{L}\p{N}_@]/u;

function escapeRe(x) {
  return String(x).replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

function mentionsMe(text) {
  if (!S.me || typeof text !== 'string' || !S.me.nickname) return false;
  if (text.includes('@全体成员')) return true;   // 全体成员也算点到我了
  const re = new RegExp('(^|[^\\p{L}\\p{N}_@])@' + escapeRe(S.me.nickname) + '(?![\\p{L}\\p{N}_@])', 'u');
  return re.test(text);
}

/* ---------------- Markdown 渲染（v0.63） ----------------
   照 agentes 0259 的移动端表格规则：表格/代码进「纸」卡片、列宽先压再横滚、
   首列冻结、>10 行折 8 行 + 「查看全部」、复制 TSV。
   安全：全部用 DOM API 造节点（textContent），绝不拼 innerHTML；
   链接只认 http(s)，优先 Android.openUrl 交给系统浏览器，其次新窗口，最后复制。
   支持子集：``` 代码块 / 表格 / # 标题 / 列表（可缩进嵌套）/ > 引用 / --- 分隔线 /
   **粗** *斜* ~~删~~ `行内码` [文字](链接) 裸链接 @提及。纯文本仍走老路径（零回归）。 */

const MD_LIST_RE = /^([ \t]*)([-*+]|\d{1,3}[.)])[ \t]+(.*)$/;
const MD_HR_RE = /^[ \t]{0,3}([-*_])(?:[ \t]*\1){2,}[ \t]*$/;
const MD_TSEP_RE = /^[ \t]*\|?[ \t]*:?-{2,}:?[ \t]*(?:\|[ \t]*:?-{2,}:?[ \t]*)+\|?[ \t]*$/;
const MD_LINK_RE = /\[([^\]\n]+)\]\((https?:\/\/[^\s)]+)\)/iy;
const MD_URL_RE = /https?:\/\//iy;

/* 围栏开头：``` 或 ~~~（3 个以上），后面的 info 里不能再出现同种围栏字符。
   isFence() 与真正解析代码块必须用同一个判据，否则会出现「认得是块、却又不解析」把整行吞掉。 */
function mdFenceOpen(line) {
  const m = /^[ \t]{0,3}(`{3,}|~{3,})(.*)$/.exec(line);
  if (!m) return null;
  if (m[2].indexOf(m[1][0]) >= 0) return null;
  const lang = ((m[2].trim().split(/\s+/)[0] || '').replace(/[^\w+#.-]/g, '')).slice(0, 20);
  return { fence: m[1], lang };
}

function mdNames(room) {
  return [...nickSet(room)].sort((a, c) => c.length - a.length);
}

function mentionHit(str, i, names) {
  if (str[i] !== '@') return '';
  const prev = i > 0 ? str[i - 1] : '';
  if (prev && RE_WORD.test(prev)) return '';
  for (const n of names) {
    if (str.startsWith(n, i + 1) && !RE_WORD.test(str[i + 1 + n.length] || '')) return n;
  }
  return '';
}

/* 老路径：把 @昵称 渲染成高亮块，其余走纯文本，不拼 HTML。
   用最长昵称匹配（昵称里可能有空格），并要求 @ 前面是词边界、
   昵称后面不是字母数字——这样 @张三 不会吃掉 @张三丰。 */
function fillMentionText(b, str, names) {
  let buf = '';
  const flush = () => {
    if (buf) { b.appendChild(document.createTextNode(buf)); buf = ''; }
  };
  let i = 0;
  while (i < str.length) {
    const hit = mentionHit(str, i, names);
    if (hit) {
      flush();
      const sp = el('span', 'mention', '@' + hit);
      if (S.me && hit === S.me.nickname) sp.classList.add('self');
      b.appendChild(sp);
      i += 1 + hit.length;
      continue;
    }
    buf += str[i++];
  }
  flush();
}

/* 有没有 markdown 特征？没有就照老路走纯文本（性能 + 零回归） */
function mdLooksRich(s) {
  if (!s) return false;
  if (/^[ \t]{0,3}(?:`{3,}|~{3,})/m.test(s)) return true;
  if (/^[ \t]{0,3}(?:#{1,6}[ \t]+\S|>[ \t]?\S|(?:[-*+]|\d{1,3}[.)])[ \t]+\S)/m.test(s)) return true;
  if (/(^|\n)[ \t]{0,3}([-*_])(?:[ \t]*\2){2,}[ \t]*(?=\n|$)/.test(s)) return true;
  if (/^[ \t]*\|?[ \t]*:?-{2,}:?[ \t]*(?:\|[ \t]*:?-{2,}:?[ \t]*)+\|?[ \t]*$/m.test(s)) return true;
  if (/`[^`\n]+`/.test(s)) return true;
  if (/\*\*[^\n]+?\*\*|__[^\n]+?__|~~[^\n]+?~~/.test(s)) return true;
  if (/\*[^\s*][^\n*]*\*/.test(s)) return true;
  if (/(^|[^\p{L}\p{N}_*])_(?![\s_])[^\n_]+_(?=$|[^\p{L}\p{N}_])/um.test(s)) return true;
  if (/https?:\/\//i.test(s)) return true;
  return false;
}

function fillBubble(b, text, room) {
  const raw = String(text == null ? '' : text);
  const norm = raw.replace(/\r\n?/g, '\n');     // 检测/渲染用归一化副本；纯文本老路径仍用原文
  if (mdLooksRich(norm)) { mdRender(b, norm, room); return; }
  fillMentionText(b, raw, mdNames(room));
}

function mdLink(label, url) {
  const a = el('a', 'md-link', label);
  a.href = url;
  a.target = '_blank';
  a.rel = 'noopener noreferrer';
  a.addEventListener('pointerdown', (e) => e.stopPropagation());
  a.onclick = (e) => { e.preventDefault(); e.stopPropagation(); mdOpenLink(url); };
  return a;
}

function mdOpenLink(url) {
  if (!/^https?:\/\//i.test(url)) return;
  if (window.Android) {
    if (typeof window.Android.openUrl === 'function') { window.Android.openUrl(url); return; }
    copyText(url);   // 旧版 APK 还没有 openUrl：复制链接，别让 WebView 把聊天页导走
    return;
  }
  let w = null;
  try { w = window.open(url, '_blank'); } catch (e) {}
  if (w) { try { w.opener = null; } catch (e) {} return; }
  copyText(url);     // 弹窗被拦（如 WebView）：退回复制
}

/* 行内：行内码、链接、粗体、斜体、删除线、裸链接、@提及。全部 DOM 节点 */
function mdInline(parent, text, names) {
  const s = String(text == null ? '' : text);
  const n = s.length;
  let buf = '';
  const flush = () => { if (buf) { parent.appendChild(document.createTextNode(buf)); buf = ''; } };
  const boundary = (i) => i <= 0 || !RE_WORD.test(s[i - 1]);
  let i = 0;
  while (i < n) {
    const ch = s[i];
    if (ch === '`') {
      const e = s.indexOf('`', i + 1);
      if (e > i + 1) { flush(); parent.appendChild(el('code', 'md-ic', s.slice(i + 1, e))); i = e + 1; continue; }
    }
    if (ch === '[') {
      MD_LINK_RE.lastIndex = i;
      const m = MD_LINK_RE.exec(s);
      if (m) { flush(); parent.appendChild(mdLink(m[1], m[2])); i = MD_LINK_RE.lastIndex; continue; }
    }
    if (ch === '*' && s[i + 1] === '*') {
      const e = s.indexOf('**', i + 2);
      if (e > i + 2) {
        flush();
        const b = el('strong');
        mdInline(b, s.slice(i + 2, e), names);
        parent.appendChild(b);
        i = e + 2; continue;
      }
    }
    if (ch === '_' && s[i + 1] === '_') {
      const e = s.indexOf('__', i + 2);
      if (e > i + 2 && boundary(i)) {
        flush();
        const b = el('strong');
        mdInline(b, s.slice(i + 2, e), names);
        parent.appendChild(b);
        i = e + 2; continue;
      }
    }
    if (ch === '~' && s[i + 1] === '~') {
      const e = s.indexOf('~~', i + 2);
      if (e > i + 2) {
        flush();
        const d = el('del');
        mdInline(d, s.slice(i + 2, e), names);
        parent.appendChild(d);
        i = e + 2; continue;
      }
    }
    if ((ch === '*' || ch === '_') && s[i + 1] !== ch && (ch !== '_' || boundary(i)) && i + 1 < n && !/\s/.test(s[i + 1])) {
      const nl = s.indexOf('\n', i);
      const lineEnd = nl < 0 ? n : nl;
      let e = -1;
      if (s.indexOf(ch, i + 2) >= 0 && s.indexOf(ch, i + 2) < lineEnd) {
        for (let j = i + 2; j < lineEnd; j++) {
          if (s[j] !== ch) continue;
          if (s[j + 1] === ch || s[j - 1] === ch) continue;
          if (ch === '_' && j + 1 < lineEnd && RE_WORD.test(s[j + 1])) continue;
          if (/\s/.test(s[j - 1])) continue;
          e = j; break;
        }
      }
      if (e > i + 1) {
        flush();
        const em = el('em');
        mdInline(em, s.slice(i + 1, e), names);
        parent.appendChild(em);
        i = e + 1; continue;
      }
    }
    MD_URL_RE.lastIndex = i;
    if ((ch === 'h' || ch === 'H') && (i <= 0 || !/[A-Za-z0-9_.\-]/.test(s[i - 1])) && MD_URL_RE.test(s)) {
      let j = i;
      while (j < n && !/[\s<>"']/.test(s[j])) j++;
      let url = s.slice(i, j);
      let trail = '';
      while (url.length > 8 && /[.,;:!?，。；：！？、]/.test(url[url.length - 1])) {
        trail = url[url.length - 1] + trail;
        url = url.slice(0, -1);
      }
      while (url.endsWith(')') && url.split('(').length < url.split(')').length) {
        trail = ')' + trail;
        url = url.slice(0, -1);
      }
      if (url.length > 8) { flush(); parent.appendChild(mdLink(url, url)); buf += trail; i = j; continue; }
    }
    const hit = mentionHit(s, i, names);
    if (hit) {
      flush();
      const sp = el('span', 'mention', '@' + hit);
      if (S.me && hit === S.me.nickname) sp.classList.add('self');
      parent.appendChild(sp);
      i += 1 + hit.length; continue;
    }
    buf += ch; i++;
  }
  flush();
}

/* 按 | 切单元格：\| 是转义、行内码里的竖线不切（复制的 TSV 才不会错位）；
   反斜杠按奇偶算：\\| = 字面反斜杠 + 列分隔，\| = 字面竖线 */
function mdCells(line) {
  let s = line.trim();
  if (s.startsWith('|')) s = s.slice(1);
  if (s.endsWith('|')) {
    let nb = 0;
    for (let k = s.length - 2; k >= 0 && s[k] === '\\'; k--) nb++;
    // 行尾边框 |：偶数个反斜杠时是分隔符（顺带把成对反斜杠折半，和行内处理一致）；奇数个是被转义的字面竖线
    if (nb % 2 === 0) s = s.slice(0, -1 - nb) + '\\'.repeat(nb / 2);
  }
  const out = [];
  let cur = '';
  let inCode = false;
  let k = 0;
  while (k < s.length) {
    const c = s[k];
    if (c === '\\') {
      let j = k;
      while (j < s.length && s[j] === '\\') j++;
      const nb = j - k;
      if (s[j] === '|') {
        if (inCode) {   // 代码范围内的竖线永远不分列
          cur += '\\'.repeat(nb % 2 ? (nb - 1) / 2 : nb / 2) + '|';
          k = j + 1;
          continue;
        }
        if (nb % 2 === 1) { cur += '\\'.repeat((nb - 1) / 2) + '|'; k = j + 1; continue; }
        cur += '\\'.repeat(nb / 2);
        out.push(cur.trim()); cur = '';
        k = j + 1; continue;
      }
      cur += '\\'.repeat(nb);
      k = j; continue;
    }
    if (c === '`') {
      if (inCode) { inCode = false; }
      else if (s.indexOf('`', k + 1) >= 0) { inCode = true; }   // 没有配对的闭合反引号就按普通字符
      cur += c; k++; continue;
    }
    if (c === '|' && !inCode) { out.push(cur.trim()); cur = ''; k++; continue; }
    cur += c; k++;
  }
  out.push(cur.trim());
  return out;
}

function mdPlain(s) {
  return String(s == null ? '' : s)
    .replace(/`([^`\n]*)`/g, '$1')
    .replace(/\*\*([^\n]+?)\*\*/g, '$1')
    .replace(/__([^\n]+?)__/g, '$1')
    .replace(/~~([^\n]+?)~~/g, '$1')
    .replace(/\[([^\]\n]+)\]\((https?:\/\/[^\s)]+)\)/g, '$1 $2');
}

/* 列表预览 / 引用里只显示纯文本（去掉 markdown 记号、压成一行） */
function mdPreview(s) {
  const t = mdPlain(String(s == null ? '' : s).replace(/\r\n?/g, '\n'));
  const out = [];
  for (const ln of t.split('\n')) {
    if (/^[ \t]{0,3}(`{3,}|~{3,})/.test(ln)) continue;                 // 围栏行
    if (MD_TSEP_RE.test(ln) || MD_HR_RE.test(ln)) continue;           // 表格分隔行 / 分隔线
    out.push(ln.replace(/^[ \t]{0,3}(#{1,6}[ \t]+|>[ \t]?|(?:[-*+]|\d{1,3}[.)])[ \t]+)/, '').replace(/\s*\|\s*/g, ' '));
  }
  return out.join(' ').replace(/\s+/g, ' ').trim();
}

/* 复制 TSV 用纯文本（去掉 markdown 记号），粘到表格软件直接对齐 */
function mdTableTsv(head, rows) {
  const out = [head.map(mdPlain).join('\t')];
  for (const r of rows) out.push(r.map(mdPlain).join('\t'));
  return out.join('\n');
}

function mdCopyBtn(text) {
  const cp = el('button', 'md-copy', '复制');
  cp.type = 'button';
  cp.addEventListener('pointerdown', (e) => e.stopPropagation());
  cp.onclick = (e) => { e.stopPropagation(); copyText(text); };
  return cp;
}

/* 表格卡片：头部「表格 · N 行」+ 复制 TSV；先压列宽再横向滚动；首列冻结；>10 行折 8 行 */
function mdTableNode(head, aligns, rows, names) {
  const cols = Math.max(head.length, aligns.length, ...rows.map((r) => r.length));
  while (head.length < cols) head.push('');
  while (aligns.length < cols) aligns.push('left');
  for (const r of rows) while (r.length < cols) r.push('');

  const box = el('div', 'md-table');
  const bar = el('div', 'md-table-h');
  bar.appendChild(el('span', 'md-tcap', '表格 · ' + rows.length + ' 行'));
  bar.appendChild(mdCopyBtn(mdTableTsv(head, rows)));
  box.appendChild(bar);

  const sc = el('div', 'md-table-sc');
  const tb = el('table');
  const thead = el('thead');
  const htr = el('tr');
  for (let c = 0; c < cols; c++) {
    const th = el('th');
    if (aligns[c] === 'right') th.classList.add('md-num');
    else if (aligns[c] === 'center') th.classList.add('md-a-c');
    mdInline(th, head[c], names);
    htr.appendChild(th);
  }
  thead.appendChild(htr);
  tb.appendChild(thead);

  // 数字列右对齐不换行（纯数字/金额/百分比）
  const numRe = /^[-+\s]*[¥$€]?[-+]?[\d,]+(?:\.\d+)?%?$/;
  const numeric = [];
  for (let c = 0; c < cols; c++) {
    numeric[c] = rows.length > 0 && rows.every((r) => numRe.test(r[c] || ''));
  }

  const tbody = el('tbody');
  const fold = rows.length > 10;
  rows.forEach((r, ri) => {
    const tr = el('tr');
    if (fold && ri >= 8) tr.classList.add('md-row-x', 'hidden');
    for (let c = 0; c < cols; c++) {
      const td = el('td');
      if (aligns[c] === 'right' || (numeric[c] && aligns[c] !== 'left')) td.classList.add('md-num');
      else if (aligns[c] === 'center') td.classList.add('md-a-c');
      else if (r[c] && r[c].length <= 12 && r[c].indexOf('\n') < 0) td.classList.add('md-short');   // 短词不换行（照 0259）
      mdInline(td, r[c], names);
      tr.appendChild(td);
    }
    tbody.appendChild(tr);
  });
  tb.appendChild(tbody);
  sc.appendChild(tb);
  box.appendChild(sc);

  if (fold) {
    const more = el('button', 'md-more', '查看全部 ' + rows.length + ' 行');
    more.type = 'button';
    more.addEventListener('pointerdown', (e) => e.stopPropagation());
    more.onclick = (e) => {
      e.stopPropagation();
      box.querySelectorAll('.md-row-x').forEach((x) => x.classList.remove('hidden'));
      more.remove();
      if (S.pinBottom) scrollBottom();
    };
    box.appendChild(more);
  }
  return box;
}

function mdCodeNode(code, lang) {
  const box = el('div', 'md-code');
  const head = el('div', 'md-code-h');
  head.appendChild(el('span', 'md-clang', lang || '代码'));
  head.appendChild(mdCopyBtn(code));
  box.appendChild(head);
  const pre = el('pre');
  pre.appendChild(el('code', '', code));
  box.appendChild(pre);
  return box;
}

function mdList(wrap, lines, i, names) {
  const n = lines.length;
  const indentOf = (s) => s.replace(/\t/g, '  ').length;
  const first = MD_LIST_RE.exec(lines[i]);
  const baseInd = indentOf(first[1]);
  const top = el(/\d/.test(first[2]) ? 'ol' : 'ul', 'md-list');
  wrap.appendChild(top);
  const stack = [{ ind: baseInd, node: top, ordered: /\d/.test(first[2]), li: null }];
  while (i < n) {
    const line = lines[i];
    if (!line.trim()) break;
    const m = MD_LIST_RE.exec(line);
    if (!m) {
      const cur0 = stack[stack.length - 1];
      if (/^[ \t]+\S/.test(line) && cur0.li) {
        cur0.li.appendChild(el('br'));
        mdInline(cur0.li, line.trim(), names);
        i++;
        continue;
      }
      break;
    }
    const ind = indentOf(m[1]);
    const ordered = /\d/.test(m[2]);
    while (stack.length > 1 && ind < stack[stack.length - 1].ind) stack.pop();
    let cur = stack[stack.length - 1];
    if (ind > cur.ind) {
      const sub = el(ordered ? 'ol' : 'ul', 'md-list');
      (cur.li || cur.node).appendChild(sub);
      cur = { ind, node: sub, ordered, li: null };
      stack.push(cur);
    } else if (ordered !== cur.ordered) {
      const nl = el(ordered ? 'ol' : 'ul', 'md-list');
      if (cur.node.parentNode) cur.node.parentNode.insertBefore(nl, cur.node.nextSibling);
      else wrap.appendChild(nl);
      cur = { ind, node: nl, ordered, li: null };
      stack[stack.length - 1] = cur;
    }
    const li = el('li');
    mdInline(li, m[3], names);
    cur.node.appendChild(li);
    cur.li = li;
    i++;
  }
  return i;
}

function mdRender(bubble, src, room) {
  bubble.classList.add('md-on');
  const names = mdNames(room);
  const wrap = el('div', 'md');
  const lines = String(src).replace(/\r\n?/g, '\n').split('\n');
  const n = lines.length;
  let i = 0;
  const isFence = (s) => !!mdFenceOpen(s);
  const isHeading = (s) => /^[ \t]{0,3}#{1,6}[ \t]+\S/.test(s);
  const isQuote = (s) => /^[ \t]{0,3}>/.test(s);
  const isTableStart = (k) => k + 1 < n && lines[k].indexOf('|') >= 0 && MD_TSEP_RE.test(lines[k + 1]);
  const isBlock = (s, k) => isFence(s) || isHeading(s) || isQuote(s) || MD_HR_RE.test(s) || MD_LIST_RE.test(s) || isTableStart(k);

  while (i < n) {
    const line = lines[i];
    if (!line.trim()) { i++; continue; }

    const fm = mdFenceOpen(line);
    if (fm) {
      const fence = fm.fence;
      const lang = fm.lang || '';
      const code = [];
      i++;
      while (i < n) {
        const cm = /^[ \t]{0,3}(`{3,}|~{3,})[ \t]*$/.exec(lines[i]);
        if (cm && cm[1][0] === fence[0] && cm[1].length >= fence.length) { i++; break; }
        code.push(lines[i]);
        i++;
      }
      wrap.appendChild(mdCodeNode(code.join('\n'), lang));
      continue;
    }

    if (isTableStart(i)) {
      const head = mdCells(lines[i]);
      const aligns = mdCells(lines[i + 1]).map((c) => {
        if (/^:.*:$/.test(c)) return 'center';
        if (/:$/.test(c)) return 'right';
        return 'left';
      });
      const rows = [];
      i += 2;
      while (i < n && lines[i].trim() && lines[i].indexOf('|') >= 0 && !isFence(lines[i])) {
        rows.push(mdCells(lines[i]));
        i++;
      }
      wrap.appendChild(mdTableNode(head, aligns, rows, names));
      continue;
    }

    const hm = /^[ \t]{0,3}(#{1,6})[ \t]+(.*?)[ \t]*#*[ \t]*$/.exec(line);
    if (hm) {
      const h = el('div', 'md-h md-h' + Math.min(hm[1].length, 3));
      mdInline(h, hm[2], names);
      wrap.appendChild(h);
      i++;
      continue;
    }

    if (MD_HR_RE.test(line)) {
      wrap.appendChild(el('hr', 'md-hr'));
      i++;
      continue;
    }

    if (isQuote(line)) {
      const q = el('div', 'md-quote');
      let firstq = true;
      while (i < n && isQuote(lines[i])) {
        if (!firstq) q.appendChild(el('br'));
        firstq = false;
        mdInline(q, lines[i].replace(/^[ \t]{0,3}>[ \t]?/, ''), names);
        i++;
      }
      wrap.appendChild(q);
      continue;
    }

    if (MD_LIST_RE.test(line)) {
      i = mdList(wrap, lines, i, names);
      continue;
    }

    const p = el('div', 'md-p');
    let firstp = true;
    while (i < n && lines[i].trim() && !isBlock(lines[i], i)) {
      if (!firstp) p.appendChild(el('br'));
      firstp = false;
      mdInline(p, lines[i], names);
      i++;
    }
    if (!firstp) wrap.appendChild(p);
    else i++;   // 兜底防死循环
  }
  bubble.appendChild(wrap);
}

function makeQuote(m) {
  const q = el('div', 'quote');
  q.appendChild(el('div', 'q-nick', m.reply_nick || '?'));
  const txt = m.reply_gone ? '原消息已撤回' : (m.reply_kind === 'image' ? '[图片]' : (m.reply_kind === 'voice' ? '[语音]' : mdPreview(m.reply_body || '')));
  q.appendChild(el('div', 'q-body', txt));
  q.onclick = (e) => { e.stopPropagation(); jumpToMessage(m.reply_to); };
  return q;
}

function msgNode(m, prev, animate) {
  // 系统消息：居中的小灰字，没有头像和气泡
  if (m.kind === 'system' && !m.revoked) {
    const n = el('div', 'sys-msg');
    n.dataset.id = m.id || m.temp;
    n.textContent = m.body;
    if (animate) n.classList.add('animate');
    return n;
  }
  const mine = m.user === S.me.id;
  const wrap = el('div', 'msg' + (mine ? ' me' : '') + (m.revoked ? ' revoked' : ''));
  if (prev && prev.user === m.user && (m.ts - prev.ts) < 300) wrap.classList.add('same');
  if (animate) wrap.classList.add('animate');
  wrap.dataset.id = m.id || m.temp;

  if (!mine) {
    const su = S.users.find((x) => x.id === m.user);
    wrap.appendChild(makeAvatar({ id: m.user, nickname: m.nick, avatar: m.avatar, role: su && su.role }, 'sm'));
  }

  const w = el('div', 'msg-wrap');
  const room = S.rooms.find((r) => r.id === m.room);
  const isDm = room && room.kind === 'dm';
  // 时间挪进气泡右下（Element X 样式）；群聊里别人发的消息上方只留名字
  if (!mine && !isDm) {
    const meta = el('div', 'msg-meta');
    const su = S.users.find((x) => x.id === m.user);
    meta.textContent = `${m.nick || '?'}${su && su.role === 'agent' ? ' 🤖' : ''}`;
    w.appendChild(meta);
  }

  const quote = (m.reply_to && !m.revoked) ? makeQuote(m) : null;

  const b = el('div', 'bubble' + (m.kind === 'image' ? ' img' : '') + (m.kind === 'file' ? ' file' : ''));
  if (m.revoked) {
    b.textContent = mine ? '你撤回了一条消息' : `${m.nick || '?'} 撤回了一条消息`;
  } else if (m.kind === 'voice') {
    if (quote) w.appendChild(quote);
    b.classList.add('voice');
    b.appendChild(voiceBubble(m));
  } else if (m.kind === 'file') {
    if (quote) w.appendChild(quote);
    const fname = m.file_name || '文件';
    const done = isDownloaded(m.body);
    const card = el('div', 'file-card' + (m.file_expired ? ' expired' : ''));
    card.dataset.key = m.body;          // 用文件地址当"是否已下载"的键
    card.appendChild(el('span', 'file-ic', m.file_expired ? '🗑' : '📎'));
    const info = el('span', 'file-info');
    info.appendChild(el('span', 'file-name', fname));
    const sz = fmtSize(m.file_size);
    if (m.file_expired) {
      info.appendChild(el('span', 'file-size', '已过期（附件保留 7 天）'));
    } else if (sz) {
      info.appendChild(el('span', 'file-size', sz));
    }
    card.appendChild(info);
    info.appendChild(el('span', 'btime file-time', fmtTime(m.ts)));
    if (!m.file_expired) {
      const dl = el('span', 'file-dl' + (done ? ' done' : ''), done ? '✓' : '↓');
      dl.title = done ? '已下载' : '点击下载';
      card.appendChild(dl);
      card.onclick = () => downloadFile(m);
    }
    b.appendChild(card);
  } else if (m.kind === 'image' && m.file_expired) {
    if (quote) w.appendChild(quote);
    const ph = el('div', 'img-expired', '🖼 图片已过期（附件保留 7 天）');
    b.appendChild(ph);
  } else if (m.kind === 'image') {
    // 图片消息：引用放气泡外面（图片气泡里塞引用会很怪）
    if (quote) w.appendChild(quote);
    const img = el('img');
    // onload 必须先于 src 赋值：缓存命中时图片可能在赋值时就已完成，事件会漏掉
    img.onload = () => { if (S.pinBottom) scrollBottom(); };
    img.loading = 'lazy';
    img.decoding = 'async';
    img.onclick = () => openLightbox(m.room, m.body);
    img.src = m.body;
    b.appendChild(img);
  } else {
    // 文本消息：引用块放进气泡里，跟微信一样
    if (quote) {
      quote.classList.add('inside');
      b.appendChild(quote);
    }
    fillBubble(b, m.body, m.room);
    if (!mine && mentionsMe(m.body)) b.classList.add('has-me');
    if (m.edited_at) b.appendChild(el('span', 'edited', '（已编辑）'));
  }
  // 时间放进气泡右下（别人、自己、群聊私聊都放；文件的时间在上面 file-card 里）；
  // 撤回的也留个时间，不然「你撤回了一条消息」不知道是几点撤的。
  if (m.kind !== 'file' && m.kind !== 'system') {
    b.appendChild(el('span', 'btime', fmtTime(m.ts)));
  }
  w.appendChild(b);

  // 结构化消息：气泡下面一排按钮（选择卡 / 审批卡共用）
  if (!m.revoked) {
    const mj = parseMeta(m.meta);
    if (mj && mj.type === 'choice' && Array.isArray(mj.options) && mj.options.length) {
      w.appendChild(makeChoiceBar(m, mj));
    }
    if (mj && mj.via_agent) {
      // 被别的 AI @ 来的回复：不单独占一行气泡，折成气泡下面一行小字
      w.appendChild(el('div', 'via-tag',
        '↳ 被「' + mj.via_agent + '」叫来答的' + (mj.read_outside ? ' · 读过外网' : '')));
    }
  }

  if (!m.revoked && m.kind !== 'system' && !m.thread_root && m.thread_count > 0) {
    const chip = el('div', 'thread-chip', '💬 ' + m.thread_count + ' 条回复');
    chip.onclick = (e) => { e.stopPropagation(); openThread(m); };
    w.appendChild(chip);
  }
  wrap.appendChild(w);
  bindMsgActions(wrap, b, m);
  return wrap;
}

/* ---------------- 选择卡 / 审批卡 ----------------
   服务端在 messages.meta 里存 JSON：
     {"type":"choice","options":[{"id":"go","label":"继续"}],"hint":"..."}
   点了按钮就走普通发消息，带 reply_to 指回这张卡 —— 所以对方（人或 agent）
   收到的是一条正常文本，不需要任何特殊通道。 */

function parseMeta(raw) {
  if (!raw || typeof raw !== 'string') return null;
  try {
    const o = JSON.parse(raw);
    return (o && typeof o === 'object' && !Array.isArray(o)) ? o : null;
  } catch (e) { return null; }
}

function makeChoiceBar(m, mj) {
  const bar = el('div', 'choice-bar');
  const picked = typeof mj.picked === 'string' ? mj.picked : '';
  mj.options.forEach((op) => {
    if (!op || typeof op !== 'object') return;
    // 只认字符串：meta 是服务端存的结构化数据，但 label 里塞个 {"toString":null}
    // 就能让 textContent 转换抛 TypeError、把整条消息列表的渲染打断（codex 审出来的 P2）。
    const id = (typeof op.id === 'string') ? op.id : '';
    if (!id) return;
    const label = (typeof op.label === 'string' && op.label) ? op.label : id;
    const btn = el('button', 'choice-btn' + (picked === id ? ' on' : ''), label);
    btn.type = 'button';
    btn.disabled = !!picked;          // 已经选过就把整排冻住
    btn.onclick = () => pickChoice(m, op);
    bar.appendChild(btn);
  });
  if (typeof mj.hint === 'string' && mj.hint) {
    bar.appendChild(el('div', 'choice-hint', mj.hint));
  }
  // 过期时间（照 agentes 审批卡的「还有多久要决定」）：meta.expires_at 是 unix 秒
  const exp = Number(mj.expires_at);
  if (exp > 0) {
    const e = el('div', 'choice-exp', expText(exp));
    e.dataset.exp = String(Math.floor(exp));
    bar.appendChild(e);
    if (exp <= nowSec()) freezeBar(bar);
  }
  return bar;
}

function nowSec() { return Date.now() / 1000 + (S.skew || 0); }

function expText(ts) {
  const left = ts - nowSec();
  if (left <= 0) return '已过期';
  if (left < 60) return '不到 1 分钟后过期';
  if (left < 3600) return Math.floor(left / 60) + ' 分钟后过期';
  if (left < 86400) return Math.floor(left / 3600) + ' 小时后过期';
  return Math.floor(left / 86400) + ' 天后过期';
}

function freezeBar(bar) {
  if (!bar || bar.classList.contains('expired')) return;
  bar.classList.add('expired');
  for (const b of bar.querySelectorAll('.choice-btn')) b.disabled = true;
}

// 每半分钟把页面上所有卡片的过期文案刷新一遍，到点了就把按钮冻住
function tickChoiceExp() {
  for (const e of document.querySelectorAll('.choice-exp[data-exp]')) {
    const ts = Number(e.dataset.exp);
    e.textContent = expText(ts);
    if (ts <= nowSec()) freezeBar(e.parentElement);
  }
}
setInterval(tickChoiceExp, 30000);

function pickChoice(m, op) {
  if (S.cur !== m.room) { toast('先切回那个会话再选'); return; }
  if (!S.ws || S.ws.readyState !== 1) { toast('还没连上服务器'); return; }
  input.value = op.label || op.id;
  autosize();
  setReply(m);                        // 带上引用，对方能看出这是对哪张卡的回复
  doSend();
}

/* 右键 / 长按打开消息操作菜单 */
function bindMsgActions(wrap, bubble, m) {
  wrap.addEventListener('contextmenu', (e) => {
    e.preventDefault();
    openMsgMenu(m, e.clientX, e.clientY);
  });
  let timer = 0;
  bubble.addEventListener('pointerdown', (e) => {
    if (e.pointerType !== 'touch') return;
    timer = setTimeout(() => openMsgMenu(m, e.clientX, e.clientY), 480);
  });
  ['pointerup', 'pointercancel', 'pointermove'].forEach((ev) =>
    bubble.addEventListener(ev, () => clearTimeout(timer)));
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

/* ---------------- 表情面板 ---------------- */

// 用空格分隔，保留爱心、手势等包含多个 Unicode 码位的完整表情。
const EMOJI_GROUPS = [
  ['常用', '😀 😂 🤣 😊 🥰 😍 😘 😎 🤔 😭 😅 🙏 👍 👏 🎉 🔥 💯 ✨ ❤️ 💪 🤗 😋 😴 🤝 👀 ✅'],
  ['笑脸', '😃 😄 😁 😆 😉 🙂 🙃 😇 🤩 🥳 😏 😌 😔 😢 😤 😡 🤯 😱 😳 🥺 🤭 🤫 🫠 🫡 🤓 🥲'],
  ['手势', '👋 🤚 🖐️ ✋ 🖖 🫱 🫲 🫳 🫴 👌 🤌 🤏 ✌️ 🤞 🫰 🤟 🤘 🤙 👈 👉 👆 👇 ☝️ 👎 ✊ 👊'],
  ['爱心', '🩷 🧡 💛 💚 💙 🩵 💜 🤎 🖤 🩶 🤍 💔 ❤️‍🔥 ❤️‍🩹 ❣️ 💕 💞 💓 💗 💖 💘 💝 💟 💌 💋 🫶'],
  ['动物', '🐶 🐱 🐭 🐹 🐰 🦊 🐻 🐼 🐨 🐯 🦁 🐮 🐷 🐸 🐵 🐔 🐧 🐦 🐤 🦆 🦉 🦋 🐢 🐬 🐳 🦄'],
  ['食物', '🍎 🍊 🍋 🍌 🍉 🍇 🍓 🫐 🍒 🍑 🥭 🍍 🥝 🍅 🥑 🌽 🍞 🥐 🍔 🍟 🍕 🍜 🍣 🍰 🍦 ☕'],
  ['符号', '⭐ 🌟 💫 ⚡ ☀️ 🌙 🌈 ☁️ ❄️ ☔ 🎵 🎶 💬 💤 ❗ ❓ ⁉️ ⭕ ❌ ⚠️ 🚫 ♻️ ➕ ➖ ➡️ 🏆'],
].map(([name, emojis]) => ({ name, emojis: emojis.split(' ') }));

const emojiPanel = $('#emojiPanel');
const btnEmoji = $('#btnEmoji');
const composer = input.closest('.composer');
const emojiTabs = el('div', 'emoji-tabs');
emojiTabs.setAttribute('role', 'tablist');
emojiTabs.setAttribute('aria-label', '表情分类');
const emojiGrid = el('div', 'emoji-grid');
emojiGrid.id = 'emojiGrid';
emojiGrid.setAttribute('role', 'tabpanel');
emojiPanel.append(emojiTabs, emojiGrid);

function selectEmojiGroup(index) {
  for (const [i, tab] of Array.from(emojiTabs.children).entries()) {
    tab.classList.toggle('active', i === index);
    tab.setAttribute('aria-selected', String(i === index));
  }
  emojiGrid.setAttribute('aria-labelledby', 'emojiTab' + index);
  emojiGrid.replaceChildren();
  for (const emoji of EMOJI_GROUPS[index].emojis) {
    const button = el('button', 'emoji-item', emoji);
    button.type = 'button';
    button.setAttribute('aria-label', '插入 ' + emoji);
    button.onclick = () => {
      const start = input.selectionStart;
      const end = input.selectionEnd;
      input.setRangeText(emoji, start, end, 'end');
      input.focus({ preventScroll: true });
      input.setSelectionRange(start + emoji.length, start + emoji.length);
      input.dispatchEvent(new Event('input', { bubbles: true }));
    };
    emojiGrid.appendChild(button);
  }
  emojiGrid.scrollTop = 0;
}

EMOJI_GROUPS.forEach((group, index) => {
  const tab = el('button', 'emoji-tab', group.name);
  tab.type = 'button';
  tab.id = 'emojiTab' + index;
  tab.setAttribute('role', 'tab');
  tab.setAttribute('aria-controls', 'emojiGrid');
  tab.onclick = () => selectEmojiGroup(index);
  emojiTabs.appendChild(tab);
});
selectEmojiGroup(0);

function positionEmojiPanel() {
  if (emojiPanel.classList.contains('hidden')) return;
  const rect = composer.getBoundingClientRect();
  const viewport = window.visualViewport;
  const left = viewport ? viewport.offsetLeft : 0;
  const top = viewport ? viewport.offsetTop : 0;
  const width = viewport ? viewport.width : window.innerWidth;
  emojiPanel.style.width = Math.min(360, width - 16, rect.width - 16) + 'px';
  emojiPanel.style.maxHeight = Math.max(0, rect.top - top - 16) + 'px';
  emojiPanel.style.left = Math.max(left + 8,
    Math.min(btnEmoji.getBoundingClientRect().left, left + width - emojiPanel.offsetWidth - 8)) + 'px';
  emojiPanel.style.top = Math.max(top + 8, rect.top - emojiPanel.offsetHeight - 8) + 'px';
}

function closeEmojiPanel() {
  emojiPanel.classList.add('hidden');
  btnEmoji.setAttribute('aria-expanded', 'false');
  syncComposer();   // 面板关了要把「有字时只露发送」的状态补上
}

// 鼠标点按钮时保留 textarea 的选区；触摸滚动仍走浏览器的默认行为。
btnEmoji.addEventListener('mousedown', (e) => e.preventDefault());
emojiPanel.addEventListener('mousedown', (e) => {
  if (e.target.closest('button')) e.preventDefault();
});
btnEmoji.onclick = () => {
  if (!emojiPanel.classList.contains('hidden')) { closeEmojiPanel(); return; }
  closeAddMenu();
  hideMention();
  emojiPanel.classList.remove('hidden');
  btnEmoji.setAttribute('aria-expanded', 'true');
  positionEmojiPanel();
};
// 只由明确的面板外点击关闭，不监听 blur，避免焦点切换引起循环。
document.addEventListener('click', (e) => {
  if (!emojiPanel.contains(e.target) && !btnEmoji.contains(e.target)) closeEmojiPanel();
}, true);
window.addEventListener('resize', positionEmojiPanel);
if (window.visualViewport) {
  window.visualViewport.addEventListener('resize', positionEmojiPanel);
  window.visualViewport.addEventListener('scroll', positionEmojiPanel);
}
new ResizeObserver(positionEmojiPanel).observe(composer);

function autosize() {
  input.style.height = 'auto';
  input.style.height = Math.min(132, input.scrollHeight) + 'px';
}

/* 空输入时输入框里显示表情，有字了就换成发送箭头（＋ 常驻左侧）。
   v0.47 起照 Element X：左边黑色圆形＋，胶囊框里右边一个「表情 / 发送」共用位。 */
function syncComposer() {
  const has = !!input.value.trim();
  const send = $('#btnSend');
  const emo = $('#btnEmoji');
  if (send) send.classList.toggle('hidden', !has);
  // 有字时右边是发送，没字时是麦克风（Element X 同款规则）；录音中整条输入区被录音条顶掉
  const mic = $('#btnMic');
  if (mic) mic.classList.toggle('hidden', has || !!S.editing);
  // 表情面板开着时要把 😀 留着 —— 不然插一个表情后输入框有字了、按钮被换成发送，
  // 面板就没地方关（codex 审出来的 P2）。
  const panelOpen = emojiPanel && !emojiPanel.classList.contains('hidden');
  if (emo) emo.classList.toggle('hidden', has && !panelOpen);
}
input.addEventListener('input', () => {
  autosize();
  syncComposer();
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
// 只由明确的面板外点击关闭；blur 后要确认焦点真的没回来 ——
// 手机输入法每敲一下就 blur/focus 一次，无条件隐藏会让候选"永远弹不出来"。
input.addEventListener('blur', () => setTimeout(() => {
  if (document.activeElement !== input) hideMention();
}, 140));
input.addEventListener('click', checkMention);
// 兜底：点面板外面就关。比 blur 可靠 —— 手机上输入法收起/弹出时 activeElement 不一定是 input。
document.addEventListener('click', (e) => {
  const pop = $('#mentionPop');
  if (!pop || pop.classList.contains('hidden')) return;
  if (pop.contains(e.target) || e.target === input) return;
  hideMention();
}, true);
$('#btnSend').onclick = doSend;
$('#btnMic').onclick = () => startRec();
$('#recCancel').onclick = () => cancelRec();
$('#recSend').onclick = () => sendRec();
document.addEventListener('visibilitychange', () => { if (document.hidden && (S.recording || REC.busy)) cancelRec(); });  // 切后台就别留麦了（等权限的那次也一起作废）

/* ---------------- 语音消息（照 agentes ADR 0100 / Edgechat useVoiceRecorder） ----------------
   流程：点 🎤 → getUserMedia → MediaRecorder(webm/opus) + Analyser 每 100ms 采一次能量 → 算 48 点波形
   → 停下后上传附件（/api/upload）→ WS 发 kind=voice + duration + wave → 服务端存 meta.voice{ms,wave}
   波形只作展示用（跟 Edgechat 一样：48 个 0-100 的数）；最多录 60 秒，到点自动发。 */

const REC = { rec: null, stream: null, ac: null, an: null, timer: 0, chunks: [], samples: [], startedAt: 0, gen: 0, recGen: 0, ext: 'webm', busy: false, ending: false, room: 0 };

function recFormat() {
  if (!window.MediaRecorder) return null;
  const fmts = [['audio/webm;codecs=opus', 'webm'], ['audio/ogg;codecs=opus', 'ogg'], ['audio/mp4', 'm4a']];
  for (const [mime, ext] of fmts) {
    try { if (MediaRecorder.isTypeSupported(mime)) return { mime, ext }; } catch (e) {}
  }
  return null;
}

function fmtVoiceMs(ms) {
  const sec = Math.max(0, Math.round((Number(ms) || 0) / 1000));
  return Math.floor(sec / 60) + ':' + String(sec % 60).padStart(2, '0');
}

function normalizeWave(samples, n = 48) {
  const v = (samples || []).map((x) => Math.min(100, Math.max(0, Math.round(Number(x) || 0))));
  if (!v.length) return [];
  if (v.length === n) return v;
  const out = [];
  if (v.length < n) {
    // 采样点比格子少（录得短）：按位置重采样把条数铺满，免得波形只有左边一小撮
    for (let i = 0; i < n; i++) out.push(v[Math.min(v.length - 1, Math.floor((i * v.length) / n))]);
    return out;
  }
  for (let i = 0; i < n; i++) {
    const a = Math.floor((i * v.length) / n);
    const b = Math.max(a + 1, Math.floor(((i + 1) * v.length) / n));
    const seg = v.slice(a, b);
    out.push(Math.round(seg.reduce((s, x) => s + x, 0) / seg.length));
  }
  return out;
}

// 没有波形数据（老消息/录的时候拿不到 Analyser）就按 id 生成一串稳定的假波形，样子像就行
function fallbackWave(seed, n = 48) {
  let st = 2166136261;
  for (const ch of String(seed || 'voice')) st = (Math.imul(st, 31) + ch.codePointAt(0)) >>> 0;
  const out = [];
  for (let i = 0; i < n; i++) {
    st = (Math.imul(st, 1664525) + 1013904223) >>> 0;
    const env = 0.68 + 0.32 * Math.sin((i / Math.max(n - 1, 1)) * Math.PI);
    out.push(Math.round((24 + (st % 68)) * env));
  }
  return out;
}

function recSample() {
  if (!REC.an) return;
  const arr = new Uint8Array(REC.an.fftSize);
  REC.an.getByteTimeDomainData(arr);
  let e = 0;
  for (let i = 0; i < arr.length; i++) { const c = (arr[i] - 128) / 128; e += c * c; }
  REC.samples.push(Math.min(100, Math.max(6, Math.round(Math.sqrt(e / arr.length) * 260))));
}

function recCloseDevices() {
  if (REC.timer) clearInterval(REC.timer);
  REC.timer = 0;
  if (REC.stream) REC.stream.getTracks().forEach((t) => t.stop());
  REC.stream = null;
  if (REC.ac) { try { REC.ac.close(); } catch (e) {} }
  REC.ac = null; REC.an = null;
}

function recUi(on) {
  const c = document.querySelector('.composer');
  if (c) c.classList.toggle('recording', on);
  $('#recBar').classList.toggle('hidden', !on);
}

async function startRec() {
  if (S.recording || REC.busy || REC.ending || !S.cur) return;
  const fmt = recFormat();
  if (!fmt || !navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
    toast('这个环境不支持录音（要用 App 或者 https 打开）');
    return;
  }
  const room = S.cur;      // 在等权限之前就把房间定下来：权限回来时用户可能已经切走了
  const attempt = ++REC.gen;
  REC.busy = true;
  try {
    const st = await navigator.mediaDevices.getUserMedia({
      audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true },
    });
    // 等权限期间被取消 / 切了会话 / 已经回到列表：迟到的授权不能在那边的页面上开始录
    if (attempt !== REC.gen || S.cur !== room || !document.body.classList.contains('chat-open')) {
      st.getTracks().forEach((t) => t.stop());
      return;
    }
    REC.stream = st;
    // 波形：拿不到 Analyser（个别 WebView）就不画实时波形，也能录能发
    try {
      REC.ac = new (window.AudioContext || window.webkitAudioContext)();
      await REC.ac.resume();
      REC.an = REC.ac.createAnalyser();
      REC.an.fftSize = 256;
      REC.ac.createMediaStreamSource(st).connect(REC.an);
    } catch (e) { REC.ac = null; REC.an = null; }
    REC.ext = fmt.ext; REC.chunks = []; REC.samples = []; REC.room = room; REC.recGen = attempt;
    const r = new MediaRecorder(st, { mimeType: fmt.mime, audioBitsPerSecond: 64000 });
    r.addEventListener('dataavailable', (ev) => { if (ev.data && ev.data.size) REC.chunks.push(ev.data); });
    r.start(250);
    REC.rec = r; REC.startedAt = performance.now(); S.recording = true;
    $('#recTime').textContent = '0:00';
    recUi(true);
    REC.timer = setInterval(() => {
      const ms = Math.round(performance.now() - REC.startedAt);
      $('#recTime').textContent = fmtVoiceMs(ms);
      recSample();
      if (ms >= 60000) sendRec();
    }, 100);
  } catch (err) {
    recCloseDevices(); S.recording = false; recUi(false);
    toast(err && err.name === 'NotAllowedError' ? '没给麦克风权限，发不了语音' : '打不开麦克风');
  } finally {
    if (attempt === REC.gen) REC.busy = false;
  }
}

async function recStop() {
  const r = REC.rec;
  REC.rec = null;
  if (r && r.state !== 'inactive') {
    await new Promise((res) => { r.addEventListener('stop', res, { once: true }); try { r.stop(); } catch (e) { res(); } });
  }
}

/* 收尾只有这一个入口：连点发送、60 秒到点、取消 撞在一起时，只有第一次进得去，
   后面的直接拿 null（不会出现「发完又被取消」「取消后还被发出去」）。
   cancel=true 只关设备丢数据；否则把 blob/wave 交给发送方。 */
async function recFinalize(cancel) {
  if (REC.ending || !S.recording) return null;
  REC.ending = true;
  const ms = Math.round(performance.now() - REC.startedAt);
  await recStop();
  const blob = cancel ? null : new Blob(REC.chunks, { type: (REC.chunks[0] && REC.chunks[0].type) || ('audio/' + REC.ext) });
  const wave = cancel ? [] : normalizeWave(REC.samples, 48);
  const ext = REC.ext;
  const gen = REC.recGen;
  S.recording = false;
  recCloseDevices(); recUi(false);
  REC.chunks = []; REC.samples = [];
  REC.ending = false;
  if (cancel) return null;
  return { blob, ext, ms, wave, gen };
}

async function finishRec() {
  return recFinalize(false);
}

async function cancelRec() {
  REC.gen++;                       // 正在等权限的那次请求也一并作废
  await recFinalize(true);
}

async function sendRec() {
  if (!S.recording || REC.ending) return;
  const room = REC.room;
  const got = await finishRec();
  if (!got) return;
  if (got.gen !== REC.gen) return;  // 收尾这期间被取消了（切会话/切后台），这条不发
  if (!got.blob.size || got.ms < 500) { toast('太短了，多录一会儿'); return; }
  const ms = Math.min(Math.round(got.ms), 60000);
  if (!S.ws || S.ws.readyState !== 1) { toast('还没连上服务器，这条没发出去'); return; }
  const name = 'voice-' + Date.now() + '.' + got.ext;
  const fd = new FormData();
  fd.append('file', new File([got.blob], name, { type: got.blob.type || ('audio/' + got.ext) }));
  toast('发送语音…');
  try {
    const d = await api('/api/upload', { method: 'POST', body: fd });
    if (typeof d.url !== 'string' || d.image) throw new Error('上传失败');
    const temp = 't' + Date.now().toString(36) + Math.random().toString(36).slice(2, 6);
    // 拿不到 Analyser（个别 WebView）就没有波形点：服务端要求至少 1 个点，补一串按文件名生成的
    const wave = (got.wave && got.wave.length) ? got.wave : fallbackWave(name, 48);
    const meta = JSON.stringify({ voice: { ms, wave } });
    const replyTo = (S.cur === room) ? (S.replyTo || 0) : 0;
    const m = {
      id: 0, room, user: S.me.id, kind: 'voice', body: d.url, meta,
      ts: Math.floor(Date.now() / 1000), nick: S.me.nickname, avatar: S.me.avatar, temp,
    };
    if (replyTo) {
      const src = (S.msgs[room] || []).find((x) => x.id === replyTo);
      m.reply_to = replyTo;
      if (src) {
        m.reply_body = src.body; m.reply_kind = src.kind; m.reply_gone = src.revoked ? 1 : 0;
        m.reply_nick = src.user === S.me.id ? S.me.nickname : (src.nick || '');
      }
    }
    (S.msgs[room] = S.msgs[room] || []).push(m);
    // 上传要时间：这期间切到别的会话了就别把气泡塞进当前屏幕，只更新旧房间的缓存
    if (S.cur === room) { appendMsgDom(m); scrollBottom(); clearCompose(); }
    bumpRoomPreview(m);
    renderRooms();
    wsSend({ t: 'send', room, kind: 'voice', body: d.url, temp, duration: ms, wave: JSON.stringify(wave), reply_to: replyTo });
  } catch (err) {
    toast((err.message || '上传失败') + '——这条录音没保存，再录一条吧');
  }
}

/* 播放：全局只有一个 Audio，点第二条就把第一条停掉（Edgechat 同款「pauseOtherVoice」） */
let voiceAudio = null;
let voiceKey = '';

function stopVoice() {
  if (voiceAudio) { try { voiceAudio.pause(); } catch (e) {} voiceAudio.src = ''; }
  voiceKey = '';
  document.querySelectorAll('.vbub.playing').forEach((x) => {
    x.classList.remove('playing');
    const b = x.querySelector('.vplay');
    if (b) b.textContent = '▶';
  });
}

function playVoice(m, box) {
  const key = String(m.id || m.temp || m.body);
  if (voiceKey === key && voiceAudio && !voiceAudio.paused) { stopVoice(); return; }
  stopVoice();
  if (!voiceAudio) { voiceAudio = new Audio(); voiceAudio.preload = 'auto'; }
  voiceAudio.onended = () => stopVoice();
  voiceKey = key;
  voiceAudio.src = m.body;
  box.classList.add('playing');
  const b = box.querySelector('.vplay');
  if (b) b.textContent = '⏸';
  const p = voiceAudio.play();
  if (p && p.catch) p.catch(() => { stopVoice(); toast('播放不了这条语音'); });
}

function voiceBubble(m) {
  const box = el('div', 'vbub' + (m.file_expired ? ' dead' : ''));
  if (m.file_expired) { box.appendChild(el('span', 'vdead', '🎤 语音已过期')); return box; }
  const mj = parseMeta(m.meta);
  const vj = (mj && mj.voice && typeof mj.voice === 'object') ? mj.voice : {};
  const ms = Number(vj.ms) || 0;
  let wave = Array.isArray(vj.wave) ? vj.wave.map((x) => Number(x) || 0) : [];
  if (!wave.length) wave = fallbackWave(m.id || m.body || 'voice', 48);
  // 气泡里最多画 32 根柱子（48 根在小屏上挤成一团像素）
  if (wave.length > 32) {
    const b32 = [];
    for (let i = 0; i < 32; i++) {
      const a = Math.floor((i * wave.length) / 32);
      const b = Math.max(a + 1, Math.floor(((i + 1) * wave.length) / 32));
      const seg = wave.slice(a, b);
      b32.push(Math.round(seg.reduce((s2, x) => s2 + x, 0) / seg.length));
    }
    wave = b32;
  }
  const top = Math.max(...wave, 1);
  const btn = el('button', 'vplay', '▶');
  btn.type = 'button';
  const bars = el('div', 'vwaves');
  wave.forEach((v) => {
    const i = el('i');
    i.style.height = Math.max(14, Math.round((v / top) * 100)) + '%';
    bars.appendChild(i);
  });
  box.appendChild(btn);
  box.appendChild(bars);
  box.appendChild(el('span', 'vdur', fmtVoiceMs(ms || 1000)));
  box.onclick = (e) => { e.stopPropagation(); playVoice(m, box); };
  // AI 转写出来的文字（服务端 meta.voice.text；没转写就没这行）
  const vt = (typeof vj.text === 'string') ? vj.text.trim() : '';
  if (vt) {
    box.classList.add('hastext');
    box.appendChild(el('div', 'vtext', vt));
    box.onclick = null;   // 有文字后整块别当播放键用，播放只认 ▶（不然点文字也想播）
    const btn2 = btn;
    btn2.onclick = (e) => { e.stopPropagation(); playVoice(m, box); };
  }
  return box;
}

function doSend() {
  const text = input.value.trim();
  if (!text || !S.cur) return;
  if (!S.ws || S.ws.readyState !== 1) {
    toast('还没连上服务器，这条没发出去');
    return; // 输入框内容保留，连上后再按发送
  }
  const room = S.cur;

  // 编辑模式：等服务器 patch 回来再更新界面，不做本地乐观修改
  if (S.editing) {
    wsSend({ t: 'edit', room, id: S.editing, body: text });
    input.value = '';
    autosize();
    clearCompose();
    $('#btnSend').disabled = true;
    return;
  }

  const replyTo = S.replyTo || 0;
  const temp = 't' + Date.now().toString(36) + Math.random().toString(36).slice(2, 6);
  const m = {
    id: 0, room, user: S.me.id, kind: 'text', body: text,
    ts: Math.floor(Date.now() / 1000), nick: S.me.nickname, avatar: S.me.avatar, temp,
  };
  if (replyTo) {
    const src = (S.msgs[room] || []).find((x) => x.id === replyTo);
    m.reply_to = replyTo;
    if (src) {
      m.reply_body = src.body; m.reply_kind = src.kind; m.reply_gone = src.revoked ? 1 : 0;
      m.reply_nick = src.user === S.me.id ? S.me.nickname : (src.nick || '');
    }
  }
  (S.msgs[room] = S.msgs[room] || []).push(m);
  appendMsgDom(m);
  scrollBottom();
  bumpRoomPreview(m);
  renderRooms();
  wsSend({ t: 'send', room, kind: 'text', body: text, temp, reply_to: replyTo });
  input.value = '';
  autosize();
  hideMention();
  clearCompose();
  syncComposer();
}

/* ---------------- 发图片 / 发文件 ---------------- */

// 单文件上限：默认 50MB，启动后从 /api/config 取服务端实际值（-max-file-mb）
const MAX_UPLOAD = 50 * 1024 * 1024;
let MAX_UPLOAD_MB = 50;

/* 能发的文件后缀白名单 —— 必须和服务端 server/api.go 的 fileExtAllow 保持一致。
   刻意不含：图片（走图片通道）、html/svg（能执行）、asp/php/jsp（服务端脚本）、
   exe/bat/msi/apk（可执行）。 */
const FILE_EXTS = [
  '.pdf', '.doc', '.docx', '.xls', '.xlsx', '.ppt', '.pptx',
  '.txt', '.md', '.csv', '.rtf', '.odt', '.ods', '.odp',
  '.zip', '.7z', '.rar', '.tar', '.gz', '.bz2', '.xz',
  '.json', '.yaml', '.yml', '.log', '.ini', '.conf',
  '.mp3', '.wav', '.m4a', '.flac', '.ogg',
  '.mp4', '.mov', '.mkv', '.webm', '.avi',
];
// 选文件时只列这些（图片走「图片」那个入口，不在这里出现）
if ($('#fileAny')) $('#fileAny').setAttribute('accept', FILE_EXTS.join(','));

function fileExtOk(name) {
  const i = (name || '').lastIndexOf('.');
  return i >= 0 && FILE_EXTS.indexOf(name.slice(i).toLowerCase()) >= 0;
}

function fmtSize(n) {
  if (!n) return '';
  const u = ['B', 'KB', 'MB', 'GB'];
  let i = 0;
  let v = n;
  while (v >= 1024 && i < u.length - 1) { v /= 1024; i += 1; }
  return (i === 0 ? String(v) : v.toFixed(v < 10 ? 1 : 0)) + ' ' + u[i];
}

function openAddMenu() {
  const btn = $('#btnAdd');
  const menu = $('#addMenu');
  menu.classList.remove('hidden');
  const r = btn.getBoundingClientRect();
  const mr = menu.getBoundingClientRect();
  let top = r.top - mr.height - 8;
  if (top < 8) top = r.bottom + 8;
  let left = r.left;
  if (left + mr.width > window.innerWidth - 8) left = window.innerWidth - mr.width - 8;
  menu.style.top = Math.round(top) + 'px';
  menu.style.left = Math.round(Math.max(8, left)) + 'px';
}

function closeAddMenu() { $('#addMenu').classList.add('hidden'); }

$('#btnAdd').onclick = (e) => {
  e.stopPropagation();
  if ($('#addMenu').classList.contains('hidden')) openAddMenu(); else closeAddMenu();
};
$('#addMenu').onclick = (e) => {
  const b = e.target.closest('button[data-pick]');
  if (!b) return;
  closeAddMenu();
  if (b.dataset.pick === 'image') $('#fileImg').click();
  else $('#fileAny').click();
};
document.addEventListener('click', () => closeAddMenu());

$('#fileImg').onchange = (e) => pickAndSend(e, 'image');
$('#fileAny').onchange = (e) => pickAndSend(e, 'file');

async function pickAndSend(e, want) {
  const f = e.target.files && e.target.files[0];
  e.target.value = '';
  if (!f || !S.cur) return;
  const lim = MAX_UPLOAD_MB * 1024 * 1024;
  if (f.size > lim) {
    toast(`文件 ${fmtSize(f.size)}，超过上限 ${MAX_UPLOAD_MB}MB`);
    return;
  }
  if (want === 'file' && !fileExtOk(f.name)) {
    toast('这种文件不能发：' + (f.name.split('.').pop() || '无后缀') + '（只支持文档/压缩包/音视频）');
    return;
  }
  const roomAtPick = S.cur; // 上传要时间，别传到用户后来切换的会话
  const fd = new FormData();
  fd.append('file', f);
  toast(want === 'image' ? '上传图片…' : '上传文件…');
  try {
    const d = await api('/api/upload', { method: 'POST', body: fd });
    // 服务端按真实内容判断是不是图片：改了扩展名的假图片会当文件发
    const kind = d.image ? 'image' : 'file';
    const temp = 't' + Date.now().toString(36);
    const m = {
      id: 0, room: roomAtPick, user: S.me.id, kind, body: d.url,
      file_name: d.name, file_size: d.size,
      ts: Math.floor(Date.now() / 1000), nick: S.me.nickname, avatar: S.me.avatar, temp,
    };
    (S.msgs[roomAtPick] = S.msgs[roomAtPick] || []).push(m);
    appendMsgDom(m);
    scrollBottom();
    bumpRoomPreview(m);
    renderRooms();
    wsSend({ t: 'send', room: roomAtPick, kind, body: d.url, file_name: d.name, file_size: d.size, temp });
    clearCompose();
  } catch (err) {
    toast(err.message);
  }
}

/* ---------------- 会话：长按置顶 / 删除 ---------------- */

let roomMenuAt = 0;   // 刚弹过菜单的时间，用来吃掉长按后触发的那次点击

function closeRoomMenu() { $('#roomMenu').classList.add('hidden'); }

function bindRoomActions(row, r) {
  let timer = 0;
  const stop = () => clearTimeout(timer);
  row.addEventListener('pointerdown', (e) => {
    if (e.pointerType !== 'touch') return;
    timer = setTimeout(() => openRoomMenu(r, e.clientX, e.clientY), 460);
  });
  ['pointerup', 'pointercancel', 'pointermove'].forEach((ev) => row.addEventListener(ev, stop));
  row.addEventListener('contextmenu', (e) => {   // 电脑上右键也行
    e.preventDefault();
    openRoomMenu(r, e.clientX, e.clientY);
  });
}

function openRoomMenu(r, x, y) {
  roomMenuAt = Date.now();
  const menu = $('#roomMenu');
  menu.innerHTML = '';
  const add = (icon, label, danger, fn) => {
    const b = el('button', danger ? 'danger' : '');
    b.appendChild(el('span', 'mi', icon));
    b.appendChild(document.createTextNode(label));
    b.onclick = (e) => { e.stopPropagation(); closeRoomMenu(); fn(); };
    menu.appendChild(b);
  };
  add('🗑', '删除聊天', true, () => deleteRoom(r));
  menu.classList.remove('hidden');
  const mr = menu.getBoundingClientRect();
  menu.style.left = Math.max(8, Math.min(x, window.innerWidth - mr.width - 8)) + 'px';
  menu.style.top = Math.max(8, Math.min(y, window.innerHeight - mr.height - 8)) + 'px';
}

document.addEventListener('click', () => closeRoomMenu());

async function deleteRoom(r) {
  try {
    await api('/api/rooms/hide', { method: 'POST', body: { room_id: r.id } });
    S.rooms = S.rooms.filter((x) => x.id !== r.id);
    delete S.msgs[r.id];
    delete S.loaded[r.id];
    if (S.cur === r.id) {
      S.cur = 0;
      document.body.classList.remove('chat-open');
      $('#msgList').innerHTML = '';
      updateChatHead();
    }
    renderRooms();
    toast('已删除，有新消息会再出现');
  } catch (e) { toast(e.message); }
}

/* ---------------- 下载文件 ---------------- */

const DL_KEY = 'amo_downloaded';

function dlMap() {
  try { return JSON.parse(localStorage.getItem(DL_KEY) || '{}'); } catch (e) { return {}; }
}
function isDownloaded(url) { return !!dlMap()[url]; }

function markDownloaded(url) {
  const m = dlMap();
  m[url] = Date.now();
  try { localStorage.setItem(DL_KEY, JSON.stringify(m)); } catch (e) { /* 存不下就算了 */ }
  document.querySelectorAll('.file-card').forEach((c) => {
    if (c.dataset.key !== url) return;
    const d = c.querySelector('.file-dl');
    if (d) { d.textContent = '✓'; d.classList.add('done'); d.title = '已下载'; }
  });
}

/* 安卓壳下载完成/失败后回调这里 */
window.amoFileDownloaded = (url) => { markDownloaded(url); toast('下载完成'); };
window.amoFileDownloadFailed = () => { toast('下载失败'); };

function downloadFile(m) {
  const name = m.file_name || '文件';
  const url = m.body;
  // /uploads/ 现在要求带身份，而下载走的是原生 DownloadManager —— 它不共享 Cookie，
  // 所以把 token 拼进地址（服务端 tokenOf 支持 ?token=）。
  // 只在这个下载链接里出现，不进页面其它地方。
  const q = '?name=' + encodeURIComponent(name) + (S.token ? '&token=' + encodeURIComponent(S.token) : '');
  const urlFull = new URL(url + q, location.href).href;
  if (isDownloaded(url)) { toast('已经下载过了：' + name); return; }
  if (window.Android && window.Android.downloadFile) {
    // 壳里走原生 DownloadManager：能知道成没成，下载完图标变 ✓
    try {
      window.Android.downloadFile(urlFull, name, url);
      toast('开始下载…');
      return;
    } catch (e) { /* 出问题就退回浏览器下载 */ }
  }
  const a = document.createElement('a');
  a.href = urlFull;
  a.download = name;
  document.body.appendChild(a);
  a.click();
  a.remove();
  markDownloaded(url);
  toast('开始下载…');
}

/* ---------------- 面板 ---------------- */

// foot 可选：给面板加一个常驻底栏（不随内容滚动），用来放主行动按钮。
function openSheet(title, body, foot) {
  $('#sheetTitle').textContent = title;
  const b = $('#sheetBody');
  b.innerHTML = '';
  b.appendChild(body);
  if (body.classList.contains('set-body')) b.classList.add('set-body');
  else b.classList.remove('set-body');
  const f = $('#sheetFoot');
  f.innerHTML = '';
  if (foot) { f.appendChild(foot); f.classList.remove('hidden'); }
  else f.classList.add('hidden');
  $('#sheet').classList.remove('hidden');
}
$('#sheetClose').onclick = () => closeSheet();
$('#sheet').onclick = (e) => { if (e.target.id === 'sheet') closeSheet(); };

function closeSheet() {
  S.sheetKind = '';
  clearInterval(agPollTimer);
  if (S.threadView && S.threadView._sheetClosed !== true) S.threadView = null;
  $('#sheet').classList.add('hidden');
  $('#sheetFoot').innerHTML = '';
  $('#sheetFoot').classList.add('hidden');
  $('#sheetBody').classList.remove('set-body');
}

/* ---------------- 好友 ---------------- */

function updateFriendBadge() {
  const b = $('#newBadge');
  if (!b) return;
  const n = S.requests.length;
  b.textContent = n > 9 ? '9+' : String(n);
  b.classList.toggle('hidden', n === 0);
}

async function refreshFriends() {
  try {
    const d = await api('/api/friends');
    S.friends = d.friends || [];
    S.requests = d.requests || [];
    S.meAdmin = !!d.admin;
    updateFriendBadge();
    // 正开着面板就顺手刷新，别让人看着旧列表
    if (S.sheetKind === 'new' && !$('#sheet').classList.contains('hidden')) openNewSheet();
  } catch (e) { /* 静默：好友列表拉不到不该影响聊天 */ }
}

async function refreshAgents() {
  try {
    const d = await api('/api/agents');
    const before = S.agents.length;
    S.agents = d.agents || [];
    // AI 列表可能比会话列表晚一步到：到了要重画，不然会话列表上少了 AI 标签
    if (before !== S.agents.length) { renderRooms(); updateChatHead(); }
    if (S.sheetKind === 'new' && !$('#sheet').classList.contains('hidden')) openNewSheet();
  } catch (e) { /* 忽略 */ }
}

async function refreshUsers() {
  try {
    const d = await api('/api/users');
    S.users = d.users || [];
    if (d.online) S.online = new Set(d.online);
    S.meAdmin = !!d.me_admin;
    updateFriendBadge();
    renderRooms();
  } catch (e) {}
}

function pickRow(u, subText) {
  const row = el('div', 'pick');
  row.appendChild(makeAvatar(u, 'sm'));
  const info = el('div', 'pick-info');
  const nm = el('div', 'pick-name');
  nm.appendChild(el('span', '', u.nickname));
  if (u.role === 'agent') nm.appendChild(el('span', 'tag ai', 'AI'));
  else if (u.role === 'admin' || u.is_admin) nm.appendChild(el('span', 'tag', '管理'));
  info.appendChild(nm);
  if (subText) info.appendChild(el('div', 'sub', subText));
  row.appendChild(info);
  return row;
}

function miniBtn(text, cls, fn) {
  const b = el('button', 'mini' + (cls ? ' ' + cls : ''), text);
  b.onclick = (e) => { e.stopPropagation(); fn(); };
  return b;
}

async function startDM(u) {
  try {
    const d = await api('/api/rooms/dm', { method: 'POST', body: { user_id: u.id } });
    closeSheet();
    await refreshRooms();
    openRoom(d.room_id);
  } catch (e) {
    toast(e.message);
    // 多半是"还不是好友"：把面板刷成最新状态
    refreshFriends(); refreshUsers();
  }
}

async function addFriend(u) {
  try {
    const d = await api('/api/friends/request', { method: 'POST', body: { user_id: u.id } });
    toast(d.status === 'accepted' ? `你和 ${u.nickname} 已经是好友了` : '好友申请已发出，等对方同意');
    await refreshFriends();
    await refreshUsers();
  } catch (e) { toast(e.message); }
}

$('#btnNew').onclick = () => openNewSheet();

function openNewSheet() {
  S.sheetKind = 'new';
  const body = el('div');

  // 1) 待处理的好友申请
  if (S.requests.length) {
    body.appendChild(el('div', 'sheet-sec', `好友请求（${S.requests.length}）`));
    for (const u of S.requests) {
      const row = pickRow(u, '想加你为好友');
      row.appendChild(miniBtn('同意', 'ok', async () => {
        try {
          await api('/api/friends/accept', { method: 'POST', body: { user_id: u.id } });
          toast('你们已经是好友了');
          await refreshFriends(); await refreshUsers();
        } catch (e) { toast(e.message); }
      }));
      row.appendChild(miniBtn('拒绝', '', async () => {
        try {
          await api('/api/friends/reject', { method: 'POST', body: { user_id: u.id } });
          await refreshFriends(); await refreshUsers();
        } catch (e) { toast(e.message); }
      }));
      body.appendChild(row);
    }
  }

  // 2) 好友
  body.appendChild(el('div', 'sheet-sec', S.friends.length ? `好友（${S.friends.length}）` : '好友'));
  if (!S.friends.length) {
    body.appendChild(el('div', 'empty-sm', S.meAdmin
      ? '还没有好友。你是管理员，下面任何人都能直接聊。'
      : '还没有好友。在下面找人加好友，同意之后就能聊了。'));
  }
  for (const u of S.friends) {
    const row = pickRow(u, '@' + u.username);
    row.appendChild(el('div', 'online' + (S.online.has(u.id) ? ' on' : '')));
    row.onclick = () => startDM(u);
    body.appendChild(row);
  }

  // 2.5) 我自己建的 AI：只有我能看到、能找
  if (S.agents.length) {
    body.appendChild(el('div', 'sheet-sec', `我的 AI（只有你能看见，${S.agents.length}）`));
    for (const ag of S.agents) {
      const row = pickRow(ag, '@' + ag.username);
      row.appendChild(miniBtn('管理', '', () => openAgentDetail(ag)));
      row.onclick = () => startDM(ag);
      body.appendChild(row);
    }
  }
  // AI 包：把我的 AI（昵称 + 设定）导出成 JSON，或从包里导入（照 agentes 的 .agentes 包思路）
  {
    const pkg = el('div', 'sheet-actions');
    if (S.agents.length) {
      const bExp = el('button', 'ghost', '导出 AI 包');
      bExp.onclick = exportAgentsPkg;
      pkg.appendChild(bExp);
    }
    const bImp = el('button', 'ghost', '导入 AI 包');
    const fIn = document.createElement('input');
    fIn.type = 'file';
    fIn.accept = '.json,application/json';
    fIn.className = 'hidden';
    fIn.onchange = async () => {
      const f = fIn.files && fIn.files[0];
      fIn.value = '';
      if (f) await importAgentsPkg(f);
    };
    bImp.onclick = () => fIn.click();
    pkg.appendChild(bImp);
    body.appendChild(pkg);
    body.appendChild(fIn);
  }

  // 3) 其他人
  // rel==='in' 的人已经在上面"好友请求"里了，这里不再重复出现
  const rest = S.users.filter((u) => u.id !== S.me.id && u.rel !== 'friend' && u.rel !== 'in');
  if (rest.length) {
    body.appendChild(el('div', 'sheet-sec',
      S.meAdmin ? '其他人（管理员可以直接聊）' : '其他人（加好友之后才能聊）'));
    for (const u of rest) {
      const sub = u.rel === 'out' ? '已经申请了，等对方同意'
        : u.rel === 'in' ? '对方申请加你（在上面处理）'
          : '@' + u.username;
      const row = pickRow(u, sub);
      if (u.can_chat) {
        row.appendChild(miniBtn('发消息', 'ok', () => startDM(u)));
      } else if (u.rel === 'out') {
        row.appendChild(el('span', 'tag', '已申请'));
      } else if (u.rel === 'in') {
        row.appendChild(el('span', 'tag', '待处理'));
      } else {
        row.appendChild(miniBtn('加好友', '', () => addFriend(u)));
      }
      // 点整行也要有反应，别做成死区
      row.onclick = () => {
        if (u.can_chat) return startDM(u);
        if (u.rel === 'out') return toast('已经申请过了，等' + u.nickname + '同意');
        if (u.rel === 'in') return toast('对方申请加你，点上面的『同意』');
        return toast('还不是好友——先加好友才能聊天');
      };
      body.appendChild(row);
    }
  }

  if (!rest.length && !S.friends.length && !S.requests.length) {
    body.appendChild(el('div', 'empty', '还没有别人注册\n把邀请码发给他'));
  }

  const actions = el('div', 'sheet-actions');
  const g = el('button', 'ghost', '建立一个群聊');
  g.onclick = openGroupSheet;
  actions.appendChild(g);
  const ai = el('button', 'ghost', '新建 AI 助手');
  ai.onclick = openNewAgentSheet;
  actions.appendChild(ai);
  body.appendChild(actions);
  openSheet('发起聊天', body);
}

/* 生成给 AI 的「配置提示词」：用户复制这段粘到任意 AI 里，对方就知道怎么接 */
function buildAgentPrompt(token, nick) {
  const base = location.origin;
  return `你现在要帮我跑一个「墨聊」聊天机器人。照着做就行，不用问太多。

## 一、连接信息

- 服务器：${base}
- 我的身份：${nick}（墨聊里的 AI 助手账号）
- 我的 token：${token}
- 所有请求都要带：Authorization: Bearer <上面那串 token>

这个 token 也能调普通接口（/api/rooms、/api/messages 等），但**不能主动开私聊、不能建群**（会 403），
它只能在已经存在的房间里说话。

## 二、必用的三个接口

1) 收消息（长轮询，挂着等）
   GET /api/agent/poll?cursor=<游标>&timeout=25
   - 有消息立刻返回，没消息就挂住 25 秒
   - timeout=0 表示立刻返回一次 —— 启动时用它取当前游标，别把历史全刷一遍
   - 返回：{"cursor": 128, "messages": [ ... ]}
   - 下次把返回的 cursor 带上，就只拿到新消息

2) 发消息
   POST /api/agent/send
   {"room": 5, "body": "在的", "reply_to": 128}
   - room 必填（消息里的 room 字段）；body 是文本；reply_to 可选（引用哪条）
   - 可选 kind: text（默认）/ image / file；后两个的 body 要传附件 URL

3) 标记已读（建议做）
   POST /api/agent/read  {"room": 5, "id": 128}

## 三、消息长这样

{"id":128,"room":5,"room_name":"夜宵小队","room_kind":"group",
 "user":2,"nick":"爱丽丝","role":"user","kind":"text",
 "body":"小墨在吗","ts":1765000000,"mine":false}

- mine=true 是我自己发的，绝对不要回，否则会自言自语
- room_kind=dm 是私聊，group 是群聊
- kind=image/file 时 body 是附件地址（/uploads/...），要下载也得带 Authorization 头

## 四、什么时候该回话

- 私聊（dm）：每条都回
- 群聊（group）：只有 body 里出现「@${nick}」才回，别人闲聊别插嘴
- mine=true：不回
- 同一条消息只回一次：把处理过的 id 记进一个 set
- 说话像真人发微信：短、直接、有情绪也行；不要"好的我明白了""希望这个回答对你有帮助"这类废话，不要总结

## 五、实现要求

- Python 3 标准库里就够（urllib/json/time/sys），**不要 pip install 任何东西**
- 断线自动重连（固定 3 秒退避），不能一个异常就退出
- 日志写文件（amo-ai.log），异常打出来继续跑
- **一台机器只跑一份**，跑两份会一句话回两遍
- 启动时先用 timeout=0 拿一次 cursor

## 六、能直接跑的骨架（把 token 填进去，把 ask_model 换成真实模型）

\`\`\`python
import json, time, urllib.request

BASE  = "${base}"
TOKEN = "${token}"
NICK  = "${nick}"

def api(path, body=None, timeout=45):
    req = urllib.request.Request(
        BASE + path,
        data=json.dumps(body).encode() if body is not None else None,
        headers={"Authorization": "Bearer " + TOKEN,
                 "Content-Type": "application/json"},
        method="POST" if body is not None else "GET")
    with urllib.request.urlopen(req, timeout=timeout) as r:
        return json.loads(r.read() or b"{}")

def send(room, text, reply_to=None):
    m = {"room": room, "body": text}
    if reply_to:
        m["reply_to"] = reply_to
    api("/api/agent/send", m)

def ask_model(text):
    # TODO 换成真正的模型调用。DeepSeek / OpenAI 兼容接口长这样：
    # req = urllib.request.Request("https://api.deepseek.com/chat/completions",
    #     data=json.dumps({"model": "deepseek-chat", "messages": [
    #         {"role": "system", "content": "你是${nick}，用中文短句聊天，别说废话"},
    #         {"role": "user", "content": text}]}).encode(),
    #     headers={"Authorization": "Bearer 你的模型key",
    #              "Content-Type": "application/json"})
    # return json.loads(urllib.request.urlopen(req, timeout=60).read())["choices"][0]["message"]["content"]
    return "收到：" + text          # 先这样验证链路通不通

def main():
    cur = api("/api/agent/poll?cursor=0&timeout=0")["cursor"]   # 只取游标
    seen = set()
    print("已连上，游标 =", cur)
    while True:
        try:
            d = api("/api/agent/poll?cursor=%d&timeout=25" % cur)
        except Exception as e:
            print("轮询失败，3 秒后重试:", e)
            time.sleep(3)
            continue
        cur = d.get("cursor", cur)
        for m in d.get("messages") or []:
            if m.get("mine") or m["id"] in seen:
                continue
            seen.add(m["id"])
            if m.get("room_kind") == "group" and ("@" + NICK) not in (m.get("body") or ""):
                continue
            try:
                send(m["room"], ask_model(m["body"] or ""), m["id"])
            except Exception as e:
                print("回复失败:", e)
        if len(seen) > 5000:
            seen.clear()

if __name__ == "__main__":
    main()
\`\`\`

## 七、请你做的事

1. 把上面骨架原样存成 amo-ai.py（token 我已经填进去了，不用改）
2. 把 ask_model() 换成真正调用模型（你有哪个模型 API 就用哪个；没有就先留着 echo 验证链路）
3. 跑起来（Windows 直接 python amo-ai.py；Linux 用 nohup 或 systemd 挂着）
4. 然后在墨聊里给我发一句话，确认我能收到回复
5. 告诉我：它跑在哪台机器、日志在哪、怎么停`;
}

/* 管理员：在手机上直接建一个 agent 账号，拿 token 去接 AI */
function openNewAgentSheet() {
  S.sheetKind = 'agent';
  const body = el('div');
  body.appendChild(el('div', 'empty-sm',
    '建一个只属于你的 AI 助手：只有你能在列表里看到它、能找它聊、能把它拉进群，别人看不到。'
    + '它没有密码，只能用 token 调 /api/agent/* 接口。'));

  const field = el('div', 'field');
  field.appendChild(el('div', '', '昵称'));
  const inp = document.createElement('input');
  inp.placeholder = '比如：小墨';
  inp.maxLength = 20;
  field.appendChild(inp);
  body.appendChild(field);

  const actions = el('div', 'sheet-actions');
  const ok = el('button', 'ghost', '创建');
  ok.onclick = async () => {
    const nick = inp.value.trim();
    if (!nick) return toast('先起个名字');
    ok.disabled = true;
    try {
      const d = await api('/api/agents', { method: 'POST', body: { nickname: nick } });
      const done = el('div');
      done.appendChild(el('div', 'sheet-sec', '创建成功'));
      done.appendChild(el('div', 'empty-sm', `昵称 ${d.nickname} · 用户名 @${d.username}`));
      done.appendChild(el('div', 'sheet-sec', 'TOKEN（只显示这一次，丢了可以换）'));
      done.appendChild(el('div', 'token-box', d.token));
      const cpToken = el('button', 'ghost', '复制 token');
      cpToken.onclick = async () => {
        try { await navigator.clipboard.writeText(d.token); toast('已复制'); }
        catch (e) { toast('复制失败，手动选中吧'); }
      };
      done.appendChild(cpToken);

      // 整段提示词：复制 → 粘给任意 AI → 它就知道怎么连、怎么收、怎么回
      const prompt = buildAgentPrompt(d.token, d.nickname);
      done.appendChild(el('div', 'sheet-sec', '把下面这段整个复制给 AI'));
      done.appendChild(el('div', 'empty-sm',
        '粘到 ChatGPT / DeepSeek / Claude / 本地模型都行，它照着这段就能把机器人搭起来跑通。'));
      const box = document.createElement('pre');
      box.className = 'prompt-box collapsed';
      box.textContent = prompt;
      done.appendChild(box);
      const toggle = el('button', 'ghost prompt-toggle', '展开全文');
      toggle.onclick = () => {
        const open = box.classList.toggle('collapsed');
        toggle.textContent = open ? '展开全文' : '收起';
      };
      done.appendChild(toggle);

      const row = el('div', 'sheet-actions');
      const cpAll = el('button', 'ghost', '复制提示词');
      cpAll.onclick = async () => {
        try {
          await navigator.clipboard.writeText(prompt);
          toast('提示词已复制，粘给 AI 就行');
        } catch (e) {
          // 老 WebView 没有 clipboard API：退回到选中
          const r = document.createRange();
          r.selectNodeContents(box);
          const sel = window.getSelection();
          sel.removeAllRanges(); sel.addRange(r);
          toast('已选中，长按复制');
        }
      };
      const back = el('button', 'ghost', '完成');
      back.onclick = () => { refreshAgents(); refreshUsers(); refreshFriends(); openNewSheet(); };
      row.appendChild(cpAll); row.appendChild(back);
      done.appendChild(row);
      $('#sheetBody').innerHTML = '';
      $('#sheetBody').appendChild(done);
      $('#sheetTitle').textContent = '新建 AI 助手';
      await refreshAgents();
    } catch (e) { toast(e.message); ok.disabled = false; }
  };
  actions.appendChild(ok);
  body.appendChild(actions);
  openSheet('新建 AI 助手', body);
  setTimeout(() => inp.focus(), 60);
}

/* AI 包：导出（把 JSON 摆在面板里，能复制也能下载）/ 导入 */
async function exportAgentsPkg() {
  try {
    const d = await api('/api/agents/export');
    const txt = JSON.stringify(d, null, 2);
    const body = el('div');
    body.appendChild(el('div', 'empty-sm',
      `包里共 ${(d.agents || []).length} 个 AI：昵称 + 设定。换台设备 / 换个账号时用「导入 AI 包」还原；token 不跟着走，导入后会生成新的。`));
    const box = document.createElement('pre');
    box.className = 'prompt-box';
    box.textContent = txt;
    body.appendChild(box);
    const bar = el('div', 'sheet-actions');
    const cp = el('button', 'ghost', '复制包内容');
    cp.onclick = async () => {
      try { await navigator.clipboard.writeText(txt); toast('已复制'); }
      catch (e) { toast('复制失败，长按选中'); }
    };
    const dl = el('button', 'ghost', '下载 .json');
    dl.onclick = () => {
      const blob = new Blob([txt], { type: 'application/json' });
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      const t = new Date();
      const pd = (n) => String(n).padStart(2, '0');
      a.href = url;
      a.download = `墨聊-AI包-${t.getFullYear()}${pd(t.getMonth() + 1)}${pd(t.getDate())}.json`;
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 3000);
    };
    bar.appendChild(cp);
    bar.appendChild(dl);
    body.appendChild(bar);
    openSheet('导出 AI 包', body);
    S.sheetKind = 'agent';
  } catch (e) { toast(e.message); }
}

async function importAgentsPkg(file) {
  try {
    const txt = await new Promise((res, rej) => {
      const fr = new FileReader();
      fr.onload = () => res(String(fr.result || ''));
      fr.onerror = () => rej(new Error('读文件失败'));
      fr.readAsText(file);
    });
    let d = null;
    try { d = JSON.parse(txt); } catch (e) { toast('这个文件不是 JSON'); return; }
    if (!d || d.format !== 'amo-agents-package' || !Array.isArray(d.agents)) { toast('这不是墨聊的 AI 包'); return; }
    if (!d.agents.length) { toast('包里没有 AI'); return; }
    const r = await api('/api/agents/import', { method: 'POST', body: { agents: d.agents } });
    await refreshAgents();
    await refreshRooms();
    await refreshUsers();
    await refreshFriends();
    // token 只在这次响应里有：摆出来让用户先复制走（丢了可以在「管理」里换）
    const body = el('div');
    body.appendChild(el('div', 'empty-sm',
      `已导入 ${r.count || 0} 个 AI。token 只显示这一次，接 bridge 前先复制走；丢了可以在「管理」里换。`));
    for (const c of (r.created || [])) {
      body.appendChild(el('div', 'sheet-sec', `${c.nickname} · @${c.username}`));
      body.appendChild(el('div', 'token-box', c.token || ''));
    }
    const bar = el('div', 'sheet-actions');
    const cp = el('button', 'ghost', '复制全部 token');
    cp.onclick = async () => {
      const all = (r.created || []).map((c) => `${c.nickname} (@${c.username})\t${c.token}`).join('\n');
      try { await navigator.clipboard.writeText(all); toast('已复制'); }
      catch (e) { toast('复制失败，长按选中'); }
    };
    const done = el('button', 'ghost', '完成');
    done.onclick = () => openNewSheet();
    bar.appendChild(cp);
    bar.appendChild(done);
    body.appendChild(bar);
    openSheet('导入成功', body);
    S.sheetKind = 'agent';
  } catch (e) { toast(e.message || '导入失败'); }
}

/* 管理单个 AI：改名、换 token、删除 */
function openAgentDetail(ag) {
  S.sheetKind = 'agent-detail';
  const body = el('div');
  body.appendChild(el('div', 'empty-sm',
    '只有你能看到和使用它。把它接到模型上：用下面的 token 调 /api/agent/* 接口（见 docs/agent.md）。'));

  const f = el('div', 'field');
  f.appendChild(el('div', '', '昵称'));
  const inp = document.createElement('input');
  inp.value = ag.nickname;
  inp.maxLength = 20;
  f.appendChild(inp);
  body.appendChild(f);

  // 设定（人设提示词）：跟着 /api/agent/context 的 prompt_hint 每次下发
  const fp = el('div', 'field');
  fp.appendChild(el('div', '', '设定（可选）'));
  const ta = document.createElement('textarea');
  ta.value = ag.prompt || '';
  ta.maxLength = 2000;
  ta.rows = 3;
  ta.placeholder = '它是谁、怎么说话、什么不做…每次它回答时都会带上';
  fp.appendChild(ta);
  body.appendChild(fp);
  body.appendChild(el('div', 'empty-sm', '设定最多 2000 个字。导出 AI 包时会跟着走。'));

  // 记忆本：它自己用 [[REMEMBER]] 记的（服务端存，prompt_hint 每次带上），主人能看/改/清空
  body.appendChild(el('div', 'sheet-sec', '记忆本'));
  const fn = el('div', 'field');
  fn.appendChild(el('div', '', '它自己记下的（每次回答都会带上；让它「记一下…」就会往这里加）'));
  const tan = document.createElement('textarea');
  tan.value = ag.notes || '';
  tan.maxLength = 4000;
  tan.rows = 4;
  tan.placeholder = '还没有笔记';
  fn.appendChild(tan);
  body.appendChild(fn);
  const rn = el('div', 'sheet-actions');
  const saveN = el('button', 'ghost', '保存笔记');
  saveN.onclick = async () => {
    try {
      const d = await api('/api/agents/notes', { method: 'POST', body: { user_id: ag.id, notes: tan.value } });
      ag.notes = d.notes || '';
      tan.value = ag.notes;
      toast('笔记存好了');
      refreshAgents();
    } catch (e) { toast(e.message); }
  };
  rn.appendChild(saveN);
  body.appendChild(rn);

  // 接入状态（v0.62）：bridge 每 25 秒心跳上报；没接过就是「还没接上」
  body.appendChild(el('div', 'sheet-sec', '接入到电脑'));
  const stBox = el('div', 'token-box');
  stBox.id = 'agBridgeBox';
  paintBridgeBox(stBox, ag.bridge);
  body.appendChild(stBox);
  const connRow = el('div', 'sheet-actions');
  const cb = el('button', 'ghost', ag.bridge ? '换一台电脑接' : '接入到我的电脑');
  cb.onclick = async () => {
    try {
      const d = await api('/api/agents/connect-code', { method: 'POST', body: { user_id: ag.id } });
      const cmd2 = 'python examples/agent_bridge.py --connect ' + d.code + ' --dir "D:\\amo-work" --base ' + location.origin;
      const box = el('div');
      box.appendChild(el('div', 'empty-sm',
        '接入码 ' + Math.ceil((d.expires_at - Date.now() / 1000) / 60) + ' 分钟内有效、只能用一次（用掉后旧电脑的 token 会失效）。在要跑 AI 的那台电脑上、bridge 所在目录跑：'));
      const pre = document.createElement('pre');
      pre.className = 'prompt-box';
      pre.style.maxHeight = '130px';
      pre.textContent = cmd2;
      box.appendChild(pre);
      box.appendChild(el('div', 'empty-sm', '--dir 是白名单根目录，按你的改；本机有 codex / claude 会自动认。跑完它会自己写配置，以后直接 python examples/agent_bridge.py 就行。'));
      const row2 = el('div', 'sheet-actions');
      const cp = el('button', 'ghost', '复制命令');
      cp.onclick = async () => { try { await navigator.clipboard.writeText(cmd2); toast('已复制'); } catch (e) { toast('复制失败，长按选中'); } };
      row2.appendChild(cp);
      box.appendChild(row2);
      box.id = 'agConnBox';
      const prev = $('#agConnBox');
      if (prev) prev.remove();
      body.insertBefore(box, connRow);
      toast('接入码已生成');
    } catch (e) { toast(e.message); }
  };
  connRow.appendChild(cb);
  body.appendChild(connRow);

  // 面板开着时每 4 秒看一眼状态（bridge 接上/在忙/掉线会自己变）
  clearInterval(agPollTimer);
  agPollTimer = setInterval(async () => {
    if (S.sheetKind !== 'agent-detail' || $('#sheet').classList.contains('hidden')) { clearInterval(agPollTimer); return; }
    try {
      const d = await api('/api/agents');
      const cur = (d.agents || []).find((x) => x.id === ag.id);
      if (cur) paintBridgeBox($('#agBridgeBox'), cur.bridge);
    } catch (e) {}
  }, 4000);

  body.appendChild(el('div', 'sheet-sec', 'TOKEN'));
  const tokBox = el('div', 'token-box', ag.token_hint ? ag.token_hint + '（完整 token 只在创建或换的时候显示一次）' : '（还没有 token）');
  body.appendChild(tokBox);

  const r1 = el('div', 'sheet-actions');
  const save = el('button', 'ghost', '保存');
  save.onclick = async () => {
    const nick = inp.value.trim();
    if (!nick) return toast('昵称不能为空');
    try {
      const d = await api('/api/agents/update', { method: 'POST', body: { user_id: ag.id, nickname: nick, prompt: ta.value } });
      toast('改好了');
      await refreshAgents();
      await refreshRooms();
      await refreshUsers();
      openAgentDetail(Object.assign({}, ag, { nickname: d.nickname || nick, prompt: d.prompt || '' }));
    } catch (e) { toast(e.message); }
  };
  const rot = el('button', 'ghost', '换 token');
  rot.onclick = async () => {
    rot.disabled = true;
    try {
      const d = await api('/api/agents/token', { method: 'POST', body: { user_id: ag.id } });
      tokBox.textContent = d.token;
      tokBox.classList.add('fresh');
      toast('新 token 已生效，旧的立刻失效');
      await refreshAgents();
    } catch (e) { toast(e.message); }
    rot.disabled = false;
  };
  r1.appendChild(save); r1.appendChild(rot);
  body.appendChild(r1);

  const r2 = el('div', 'sheet-actions');
  const del = el('button', 'ghost danger', '删除这个 AI');
  let armed = false;
  del.onclick = async () => {
    if (!armed) {
      armed = true;
      del.textContent = '真的要删？再点一次';
      del.classList.add('armed');
      return;
    }
    del.disabled = true;
    try {
      await api('/api/agents/delete', { method: 'POST', body: { user_id: ag.id } });
      toast('已删除');
      await refreshAgents();
      await refreshRooms();
      await refreshUsers();
      openNewSheet();
    } catch (e) { toast(e.message); del.disabled = false; }
  };
  r2.appendChild(del);
  body.appendChild(r2);
  body.appendChild(el('div', 'empty-sm', '删除后它会退出所有群、token 立刻失效；已经发过的消息会留在原处。'));

  openSheet('管理 AI：' + ag.nickname, body);
}

function openGroupSheet() {
  const body = el('div');
  const field = el('div', 'field');
  field.appendChild(el('div', '', '群名称'));
  const nameInput = document.createElement('input');
  nameInput.placeholder = '比如：夜猫子';
  field.appendChild(nameInput);
  body.appendChild(field);

  const chosen = new Set();
  // 普通用户只能拉好友进群（服务端也会拦），管理员不限
  const others = [...S.users, ...S.agents].filter((u) => u.id !== S.me.id
    && (u.can_chat || (u.role === 'agent' && u.agent_owner === S.me.id)));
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

// 群设置面板（分区照 tailchat GroupDetail：群信息 / 群选项 / 群成员 / 邀请；
// 开关行照 Element X PreferenceSwitch；群描述文案照 agentes-chat「频道描述」；
// 慢速模式文案照 tailchat SlowModeSettings）
async function reopenGroupSettings() {
  await refreshRooms();
  updateChatHead();
  if (!$('#sheet').classList.contains('hidden')) $('#btnMembers').click();
}

function prefRow(title, sub, on, can, onToggle) {
  const b = el('button', 'pref-switch' + (on ? ' on' : '') + (can ? '' : ' disabled'));
  b.type = 'button';
  b.disabled = !can;
  const t = el('div', 'pref-text');
  t.appendChild(el('div', 'pref-title', title));
  t.appendChild(el('div', 'pref-sub', sub));
  b.appendChild(t);
  b.appendChild(el('span', 'sw'));
  if (can) b.onclick = onToggle;
  return b;
}

function openGroupInfoEditor(r) {
  const body = el('div');
  const f1 = el('div', 'field');
  f1.appendChild(el('div', '', '群名称'));
  const ni = document.createElement('input');
  ni.value = r.name || '';
  ni.maxLength = 30;
  f1.appendChild(ni);
  body.appendChild(f1);
  const f2 = el('div', 'field');
  f2.appendChild(el('div', '', '群描述'));
  const ta = document.createElement('textarea');
  ta.value = r.description || '';
  ta.maxLength = 120;
  ta.rows = 3;
  ta.placeholder = '这个群是关于什么的？';
  f2.appendChild(ta);
  body.appendChild(f2);
  body.appendChild(el('div', 'empty-sm', '群描述最多 120 个字'));
  const actions = el('div', 'sheet-actions');
  const ok = el('button', 'ghost', '保存');
  ok.onclick = async () => {
    const name = ni.value.trim();
    if (!name) { toast('起个群名'); return; }
    try {
      await api('/api/rooms/settings', { method: 'POST', body: { room_id: r.id, name, description: ta.value.trim() } });
      toast('已保存');
      await reopenGroupSettings();
    } catch (e) { toast(e.message); }
  };
  actions.appendChild(ok);
  body.appendChild(actions);
  openSheet('编辑群信息', body);
  // 编辑弹层用单独的 sheetKind：这期间别人改设置（room_meta）重画的是群设置面板，
  // 不会把我这边还没保存的输入冲掉
  S.sheetKind = 'groupinfo';
}

function renderGroupSettings(r, members, body) {
  const admins = r.admins || [];
  const iAmOwner = r.owner === S.me.id || S.meAdmin;
  const canEdit = iAmOwner || (!r.owner_only && admins.includes(S.me.id));
  const denyTxt = '（只有群主或群管理员能改）';

  // ---- 群信息（tailchat 概述 / agentes 频道详情）----
  body.appendChild(el('div', 'sheet-sec', '群信息'));
  const info = el('div', 'info-rows');
  const row1 = el('div', 'info-row');
  row1.appendChild(el('div', 'info-k', '群名称'));
  row1.appendChild(el('div', 'info-v', r.name || ''));
  info.appendChild(row1);
  const row2 = el('div', 'info-row');
  row2.appendChild(el('div', 'info-k', '群描述'));
  row2.appendChild(el('div', 'info-v' + (r.description ? '' : ' muted'), r.description || '这个群是关于什么的？'));
  info.appendChild(row2);
  body.appendChild(info);
  if (canEdit) {
    const eb = el('button', 'ghost info-edit', '编辑群信息');
    eb.onclick = () => openGroupInfoEditor(r);
    body.appendChild(eb);
  }

  // ---- 群选项 ----
  body.appendChild(el('div', 'sheet-sec', '群选项'));

  // 自主回复（agentes-chat「他何时回复 / 自主回复」）
  body.appendChild(prefRow('自主回复',
    r.auto_route ? '话题需要时就回复，无需 @（开了会多花模型调用）' : '仅在被提及时回复' + (canEdit ? '' : denyTxt),
    !!r.auto_route, canEdit, async () => {
      try {
        const d = await api('/api/rooms/route', { method: 'POST', body: { room_id: r.id, enabled: !r.auto_route } });
        r.auto_route = !!d.auto_route;
        toast(r.auto_route ? '已开启自主回复' : '已改为仅在被提及时回复');
        await reopenGroupSettings();
      } catch (e) { toast(e.message); }
    }));

  // 慢速模式（tailchat SlowModeSettings）
  const slowOn = (r.slow_interval || 0) > 0;
  body.appendChild(prefRow('限制成员的发送频率', '每位成员独立计数，系统消息和机器人不受限制' + (canEdit ? '' : denyTxt),
    slowOn, canEdit, async () => {
      try {
        const payload = slowOn
          ? { room_id: r.id, slow_interval: 0 }
          : { room_id: r.id, slow_interval: 60, slow_max: 1 };
        const d = await api('/api/rooms/settings', { method: 'POST', body: payload });
        r.slow_interval = d.slow_interval || 0;
        r.slow_max = d.slow_max || 0;
        toast(slowOn ? '已关闭慢速模式' : '已开启慢速模式：每分钟最多 1 条');
        await reopenGroupSettings();
      } catch (e) { toast(e.message); }
    }));
  if (slowOn) {
    const sr = el('div', 'slow-row');
    sr.appendChild(el('span', '', '每'));
    const ivSel = document.createElement('select');
    const ivs = [[60, '1 分钟'], [300, '5 分钟'], [600, '10 分钟'], [1800, '30 分钟'], [3600, '60 分钟']];
    if (!ivs.some((x) => x[0] === r.slow_interval)) ivs.push([r.slow_interval, r.slow_interval + ' 秒']);
    ivs.sort((a, b) => a[0] - b[0]);
    for (const [v, lab] of ivs) {
      const o = document.createElement('option');
      o.value = String(v); o.textContent = lab; ivSel.appendChild(o);
    }
    ivSel.value = String(r.slow_interval);
    ivSel.disabled = !canEdit;
    sr.appendChild(ivSel);
    sr.appendChild(el('span', '', '内最多发送'));
    const mxSel = document.createElement('select');
    const mxs = [1, 2, 3, 5, 10, 20];
    if (!mxs.includes(r.slow_max)) mxs.push(r.slow_max || 1);
    mxs.sort((a, b) => a - b);
    for (const v of mxs) {
      const o = document.createElement('option');
      o.value = String(v); o.textContent = v + ' 条'; mxSel.appendChild(o);
    }
    mxSel.value = String(r.slow_max || 1);
    mxSel.disabled = !canEdit;
    sr.appendChild(mxSel);
    const save = async () => {
      try {
        const d = await api('/api/rooms/settings', { method: 'POST', body: { room_id: r.id, slow_interval: Number(ivSel.value), slow_max: Number(mxSel.value) } });
        r.slow_interval = d.slow_interval || 0;
        r.slow_max = d.slow_max || 0;
        toast('已保存慢速模式');
      } catch (e) { toast(e.message); }
    };
    ivSel.onchange = save;
    mxSel.onchange = save;
    body.appendChild(sr);
  }

  // 仅群主可改设置（tailchat 角色/权限）
  body.appendChild(prefRow('仅群主可改设置',
    r.owner_only ? '只有群主能改群名称、群描述和群选项' : '群主和群管理员都能改群名称、群描述和群选项',
    !!r.owner_only, iAmOwner, async () => {
      try {
        const d = await api('/api/rooms/settings', { method: 'POST', body: { room_id: r.id, owner_only: !r.owner_only } });
        r.owner_only = !!d.owner_only;
        toast(r.owner_only ? '已改为仅群主可改设置' : '群主和群管理员都能改了');
        await reopenGroupSettings();
      } catch (e) { toast(e.message); }
    }));

  // ---- 群成员（tailchat「成员管理」：搜索 + 设管理员 / 移出）----
  body.appendChild(el('div', 'sheet-sec', '群成员（' + members.length + '）'));
  const memSearch = document.createElement('input');
  memSearch.className = 'mem-search';
  memSearch.placeholder = '搜索成员';
  body.appendChild(memSearch);
  const memList = el('div');
  body.appendChild(memList);

  const drawMem = () => {
    memList.innerHTML = '';
    const q = memSearch.value.trim().toLowerCase();
    const shown = members.filter((u) => !q
      || (u.nickname || '').toLowerCase().includes(q)
      || (u.username || '').toLowerCase().includes(q));
    if (!shown.length) {
      memList.appendChild(el('div', 'empty-sm', '没有找到“' + q + '”'));
      return;
    }
    const meRoomAdmin = admins.includes(S.me.id);
    for (const u of shown) {
      const row = el('div', 'pick');
      row.appendChild(makeAvatar(u, 'sm'));
      const info = el('div', 'pick-info');
      const nm = el('div', 'pick-name', u.nickname + (u.id === S.me.id ? '（我）' : ''));
      if (u.id === r.owner) nm.appendChild(el('span', 'tag', '群主'));
      else if (admins.includes(u.id)) nm.appendChild(el('span', 'tag', '管理员'));
      info.appendChild(nm);
      info.appendChild(el('div', 'sub', '@' + u.username));
      row.appendChild(info);
      row.appendChild(el('div', 'online' + (S.online.has(u.id) ? ' on' : '')));
      const acts = el('div', 'mem-acts');
      const canSetAdmin = iAmOwner && u.role === 'user' && u.id !== r.owner && u.id !== S.me.id;
      if (canSetAdmin) {
        const isAd = admins.includes(u.id);
        acts.appendChild(miniBtn(isAd ? '取消管理员' : '设管理员', '', async () => {
          try {
            await api('/api/rooms/admin', { method: 'POST', body: { room_id: r.id, user_id: u.id, admin: !isAd } });
            toast(isAd ? '已取消管理员' : '已设为管理员');
            await reopenGroupSettings();
          } catch (e) { toast(e.message); }
        }));
      }
      const canKick = u.id !== S.me.id && u.id !== r.owner
        && (iAmOwner || (meRoomAdmin && !admins.includes(u.id)));
      if (canKick) {
        acts.appendChild(miniBtn('移出', '', async () => {
          if (!window.confirm('把 ' + u.nickname + ' 移出群聊？')) return;
          try {
            await api('/api/rooms/kick', { method: 'POST', body: { room_id: r.id, user_id: u.id } });
            toast('已把 ' + u.nickname + ' 移出群聊');
            await reopenGroupSettings();
          } catch (e) { toast(e.message); }
        }));
      }
      if (acts.children.length) row.appendChild(acts);
      memList.appendChild(row);
    }
  };
  memSearch.oninput = drawMem;
  drawMem();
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
  const inRoom = new Set(members.map((u) => u.id));
  if (r.kind === 'group') {
    renderGroupSettings(r, members, body);

    // 邀请进群：可以在聊天中途把人拉进来（普通用户只能拉好友，管理员不限）
    const cand = [...S.users, ...S.agents].filter((u) => u.id !== S.me.id && !inRoom.has(u.id)
      && (u.can_chat || (u.role === 'agent' && (u.agent_owner === S.me.id))));
    if (cand.length) {
      body.appendChild(el('div', 'sheet-sec',
        S.meAdmin ? '邀请进群（管理员可以拉任何人）' : '邀请进群（只能拉好友）'));
      for (const u of cand) {
        const row = pickRow(u, '@' + u.username);
        row.appendChild(miniBtn('邀请', 'ok', () => inviteToGroup(r, u)));
        body.appendChild(row);
      }
    } else if (!S.meAdmin) {
      body.appendChild(el('div', 'empty-sm', '没有可邀请的人了——先加好友，或者对方已经在群里。'));
    }
  } else {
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
  }

  openSheet(r.kind === 'dm' ? '聊天对象' : '群设置', body);
  S.sheetKind = 'members';
};

async function inviteToGroup(r, u) {
  try {
    const d = await api('/api/rooms/members', { method: 'POST', body: { room_id: r.id, users: [u.id] } });
    if (d && d.count) toast(`已把 ${u.nickname} 拉进群`);
    else toast('对方已经在群里了');
    await refreshRooms();
    // 面板还开着就重画一次，列表立刻更新
    if (S.sheetKind === 'members' && !$('#sheet').classList.contains('hidden')) $('#btnMembers').click();
  } catch (e) { toast(e.message); }
}

$('#btnBack').onclick = () => {
  cancelRec();
  document.body.classList.remove('chat-open');
  S.cur = 0;
  renderRooms();
};

$('#search').oninput = (e) => { S.filter = e.target.value; renderRooms(); };
$('#search').addEventListener('keydown', (e) => {
  if (e.key !== 'Enter') return;
  const q = e.target.value.trim();
  if (!q) return;
  e.preventDefault();
  openSearch(q);
});



/* ---------------- 回到底部 / 新消息提示 ---------------- */

function updateJump() {
  const j = $('#jump');
  if (!j) return;
  if (isAtBottom()) { j.classList.add('hidden'); S.pending = 0; return; }
  j.classList.remove('hidden');
  const t = $('#jumpTxt');
  if (S.pending) { t.textContent = S.pending > 99 ? '99+' : String(S.pending); j.classList.add('has-n'); }
  else { t.textContent = ''; j.classList.remove('has-n'); }
}
$('#jump').onclick = () => { S.pending = 0; scrollBottom(); updateJump(); };
$('#msgList').addEventListener('scroll', () => {
  if (!S.autoScroll) S.pinBottom = isAtBottom();
  updateJump();
}, { passive: true });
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
  // 只要 @ 前面不是字母/数字/@ 就算触发：中文紧贴着打（「你好@阿」）也得弹出来。
  // 旧写法要求前面是空白或标点，中文场景下等于只有开头能用。
  const m = input.value.slice(0, pos).match(/(^|[^\w@])@([^\s@]{0,12})$/);
  if (!m) { hideMention(); return; }
  const q = m[2].toLowerCase();
  const ALL = { id: 0, nickname: '全体成员' };
  let list = roomMembers(S.cur).filter((u) => u.id !== S.me.id && (!q || u.nickname.toLowerCase().includes(q)));
  // 「全体成员」排最前面：输入 @ 或 @全/all 时都能选中
  if (!q || '全体成员'.includes(q) || 'all'.includes(q)) list = [ALL, ...list];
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
  const mm = input.value.slice(0, pos).match(/(^|[^\w@])@([^\s@]{0,12})$/);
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
  openLightboxList((S.msgs[room] || []).filter((m) => m.kind === 'image').map((m) => m.body), src);
}

function openLightboxList(list, src) {
  lbList = (list || []).slice();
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

/* ---------------- 撤回 / 编辑 / 引用 / 搜索 ---------------- */

let menuOpenedAt = 0;

function closeMsgMenu() { $('#msgMenu').classList.add('hidden'); }

function openMsgMenu(m, x, y) {
  const menu = $('#msgMenu');
  menu.innerHTML = '';
  const mine = m.user === S.me.id;
  const add = (icon, label, danger, fn) => {
    const btn = el('button', danger ? 'danger' : '');
    btn.appendChild(el('span', 'mi', icon));
    btn.appendChild(document.createTextNode(label));
    btn.onclick = (e) => { e.stopPropagation(); closeMsgMenu(); fn(); };
    menu.appendChild(btn);
  };
  if (!m.revoked) add('↩', '回复', false, () => setReply(m));
  if (!m.revoked && m.kind === 'text') add('⧉', '复制', false, () => copyText(m.body));
  if (!m.revoked && m.id) add('🔗', '复制链接', false, () => copyText(msgLink(m)));
  if (!m.revoked && m.id && !m.thread_root && m.kind !== 'system') add('💬', m.thread_count ? '看话题（' + m.thread_count + '）' : '话题里回复', false, () => openThread(m));
  if (!m.revoked && mine && m.kind === 'text') add('✎', '编辑', false, () => startEdit(m));
  if (!m.revoked && mine) add('⌫', '撤回', true, () => doRevoke(m));
  if (!menu.children.length) return;

  menu.classList.remove('hidden');
  const r = menu.getBoundingClientRect();
  const clamp = (v, min, max) => Math.max(min, Math.min(v, max));
  menu.style.left = clamp(x, 8, window.innerWidth - r.width - 8) + 'px';
  menu.style.top = clamp(y, 8, window.innerHeight - r.height - 8) + 'px';
  menuOpenedAt = Date.now();
}

document.addEventListener('click', (e) => {
  if (Date.now() - menuOpenedAt < 350) return;
  if (e.target.closest && e.target.closest('#msgMenu')) return;
  closeMsgMenu();
}, true);
$('#msgList').addEventListener('scroll', closeMsgMenu, { passive: true });

function setReply(m) {
  S.editing = 0;
  S.replyTo = m.id || 0;
  const bar = $('#composeBar');
  bar.classList.remove('hidden');
  bar.classList.remove('editing');
  $('#cbIcon').textContent = '↩';
  const who = m.user === S.me.id ? '自己' : (m.nick || '');
  const what = m.kind === 'image' ? '[图片]' : (m.revoked ? '已撤回' : m.body);
  $('#cbText').textContent = `回复 ${who}：${what}`;
  input.focus();
}

function startEdit(m) {
  S.replyTo = 0;
  S.editing = m.id;
  const bar = $('#composeBar');
  bar.classList.remove('hidden');
  bar.classList.add('editing');
  $('#cbIcon').textContent = '✎';
  $('#cbText').textContent = '正在编辑，回车保存';
  input.value = m.body;
  autosize();
  input.focus();
  const n = input.value.length;
  try { input.setSelectionRange(n, n); } catch (e) {}
  $('#btnSend').disabled = !input.value.trim();
}

function clearCompose() {
  const wasEdit = !!S.editing;
  S.replyTo = 0;
  S.editing = 0;
  $('#composeBar').classList.add('hidden');
  $('#cbText').textContent = '';
  return wasEdit;
}

$('#cbCancel').onclick = () => {
  if (clearCompose()) {
    input.value = '';
    autosize();
    $('#btnSend').disabled = true;
  }
};

function doRevoke(m) {
  if (!window.confirm('撤回这条消息？对方就看不到了')) return;
  wsSend({ t: 'revoke', room: m.room, id: m.id });
}

function copyText(t) {
  const done = () => toast('已复制');
  const fail = () => toast('复制失败');
  if (navigator.clipboard && window.isSecureContext) {
    navigator.clipboard.writeText(t).then(done, fail);
    return;
  }
  // HTTP 下没有 clipboard API，退回老办法
  const ta = document.createElement('textarea');
  ta.value = t;
  ta.style.position = 'fixed';
  ta.style.opacity = '0';
  document.body.appendChild(ta);
  ta.select();
  try { document.execCommand('copy') ? done() : fail(); } catch (e) { fail(); }
  ta.remove();
}

/* 服务端发来的消息变更（编辑 / 撤回） */
function onPatch(m) {
  // 话题面板里的那条（编辑/撤回）也要跟着变；只重画面板、不丢正在打字的输入
  if (m.thread_root > 0 && S.threadView && S.threadView.room === m.room && S.threadView.root === m.thread_root) {
    const i = S.threadView.msgs.findIndex((x) => x.id === m.id);
    if (i >= 0) {
      S.threadView.msgs[i] = m;
      const inp = $('#threadInput');
      const keep = inp ? inp.value : '';
      const wasFocus = inp && document.activeElement === inp;
      drawThreadSheet();
      const inp2 = $('#threadInput');
      if (inp2) { inp2.value = keep; if (wasFocus) inp2.focus(); }
    }
    return;
  }
  const list = S.msgs[m.room];
  if (!list) return;
  const i = list.findIndex((x) => x.id === m.id);
  if (i < 0) return;
  list[i] = m;
  if (m.room === S.cur) {
    const st = $('#msgList').scrollTop;
    rerenderMsgs();
    $('#msgList').scrollTop = st;
    if (S.editing === m.id) clearCompose();
  }
  bumpRoomPreview(m);
  renderRooms();
}

function jumpToMessage(id) {
  const node = $('#msgList').querySelector(`.msg[data-id="${id}"]`);
  if (!node) { toast('这条消息不在这段历史里'); return; }
  node.scrollIntoView({ block: 'center', behavior: 'smooth' });
  node.classList.remove('flash');
  void node.offsetWidth;
  node.classList.add('flash');
  setTimeout(() => node.classList.remove('flash'), 1400);
}

/* 搜索消息 */
async function openSearch(q) {
  const body = el('div');
  body.appendChild(el('div', 'empty', '搜索中…'));
  openSheet(`搜“${q}”`, body);
  const tipText = '过滤：from:昵称　in:群名　has:image|file|voice　可以和关键词一起写，比如 from:小墨 has:image';
  const addTip = () => {
    const t = el('div', 'empty-sm', tipText);
    t.style.margin = '0 0 8px';
    body.appendChild(t);
  };
  try {
    const d = await api('/api/search?q=' + encodeURIComponent(q));
    const hits = d.hits || [];
    body.innerHTML = '';
    addTip();
    if (!hits.length) { body.appendChild(el('div', 'empty', '没找到相关消息')); return; }
    for (const h of hits) {
      const row = el('div', 'hit');
      const top = el('div', 'hit-top');
      top.appendChild(el('span', 'hit-room', h.room_name + (h.room_kind === 'dm' ? '（私聊）' : '')));
      if (h.room_kind !== 'dm') top.appendChild(el('span', '', h.nick));
      top.appendChild(el('span', '', fmtTime(h.ts)));
      row.appendChild(top);
      row.appendChild(el('div', 'hit-body', h.kind === 'image' ? '[图片]' : h.kind === 'voice' ? '[语音]' : h.body));
      row.onclick = async () => {
        $('#sheet').classList.add('hidden');
        if (S.cur !== h.room) await openRoom(h.room);
        setTimeout(() => jumpToMessage(h.id), 250);
      };
      body.appendChild(row);
    }
  } catch (e) {
    body.innerHTML = '';
    body.appendChild(el('div', 'empty', e.message));
  }
}

// Esc 走和返回键同一套优先级（关最上层那个）
document.addEventListener('keydown', (e) => {
  if (e.key !== 'Escape') return;
  amoBack();
});

/* ---------------- 个人侧边栏（点头像） ---------------- */

function openMeMenu() {
  const m = $('#meMenu');
  if (!S.me) return;
  $('#mmName').textContent = S.me.nickname;
  $('#mmHandle').textContent = '@' + (S.me.username || '');
  const av = $('#mmAvatar');
  av.innerHTML = '';
  if (S.me.avatar) {
    const img = el('img');
    img.src = S.me.avatar;
    av.appendChild(img);
  } else {
    av.textContent = initial(S.me.nickname);
  }
  av.style.background = hueOf(S.me.id);
  $('#mmServerVal').textContent = location.host;
  m.classList.remove('hidden');
  $('#meScrim').classList.remove('hidden');
  requestAnimationFrame(() => m.classList.add('open'));
}

function closeMeMenu() {
  const m = $('#meMenu');
  if (!m || m.classList.contains('hidden')) return false;
  m.classList.remove('open');
  $('#meScrim').classList.add('hidden');
  setTimeout(() => m.classList.add('hidden'), 210);
  return true;
}

/* ---------------- 设置：昵称 / 头像 ---------------- */

// 把图片缩到 max 边长以内再上传：头像显示最大 72px，没必要传原图。
// 顺带把「上传 5MB 图片当 40px 头像用」这种浪费挡在客户端。
function shrinkImage(file, max) {
  return new Promise((resolve, reject) => {
    const url = URL.createObjectURL(file);
    const img = new Image();
    img.onload = () => {
      URL.revokeObjectURL(url);
      const scale = Math.min(1, max / Math.max(img.width, img.height));
      const w = Math.max(1, Math.round(img.width * scale));
      const h = Math.max(1, Math.round(img.height * scale));
      const c = document.createElement('canvas');
      c.width = w;
      c.height = h;
      const ctx = c.getContext('2d');
      ctx.imageSmoothingQuality = 'high';
      ctx.drawImage(img, 0, 0, w, h);
      c.toBlob((b) => (b ? resolve(b) : reject(new Error('图片处理失败'))), 'image/png');
    };
    img.onerror = () => { URL.revokeObjectURL(url); reject(new Error('这张图打不开')); };
    img.src = url;
  });
}

function openSettings() {
  closeMeMenu();
  const body = el('div', 'set-body');
  let avatar = S.me.avatar || '';

  // --- 资料头：头像 + 名字 + 账号 ---
  const idBox = el('div', 'set-id');
  let av = makeAvatar({ ...S.me, avatar }, 'xl');
  idBox.appendChild(av);
  const idText = el('div', 'set-id-text');
  const idName = el('div', 'set-id-name', S.me.nickname || '—');
  idText.appendChild(idName);
  idText.appendChild(el('div', 'set-id-handle', '@' + (S.me.username || '')));
  idBox.appendChild(idText);
  body.appendChild(idBox);

  // --- 头像操作 ---
  const acts = el('div', 'set-actions');
  const btnPick = el('button', 'set-soft', '换头像');
  acts.appendChild(btnPick);
  let btnClear = null;
  if (avatar) {
    btnClear = el('button', 'set-ghost', '用回首字母');
    btnClear.onclick = () => {
      avatar = '';
      const nv = makeAvatar({ ...S.me, avatar: '' }, 'xl');
      av.replaceWith(nv);
      av = nv;
      btnClear.classList.add('hidden');
    };
    acts.appendChild(btnClear);
  }
  body.appendChild(acts);
  body.appendChild(el('div', 'set-sec', '基本资料'));

  const fileIn = document.createElement('input');
  fileIn.type = 'file';
  fileIn.accept = 'image/*';
  fileIn.className = 'hidden';
  body.appendChild(fileIn);
  btnPick.onclick = () => fileIn.click();
  fileIn.onchange = async (e) => {
    const f = e.target.files && e.target.files[0];
    e.target.value = '';
    if (!f) return;
    if (f.size > 10 * 1024 * 1024) { toast('图片太大了（10MB 以内）'); return; }
    try {
      toast('处理中…');
      const blob = await shrinkImage(f, 256);
      const fd = new FormData();
      fd.append('file', new File([blob], 'avatar.png', { type: 'image/png' }));
      const d = await api('/api/upload', { method: 'POST', body: fd });
      if (!d.image) { toast('这不是图片'); return; }
      avatar = d.url;
      const nv = makeAvatar({ ...S.me, avatar }, 'xl');
      av.replaceWith(nv);
      av = nv;
      if (btnClear) btnClear.classList.remove('hidden');
      else {
        btnClear = el('button', 'set-ghost', '用回首字母');
        btnClear.onclick = () => {
          avatar = '';
          const nv2 = makeAvatar({ ...S.me, avatar: '' }, 'xl');
          av.replaceWith(nv2);
          av = nv2;
          btnClear.classList.add('hidden');
        };
        acts.appendChild(btnClear);
      }
      toast('已选好，记得点保存');
    } catch (err) {
      toast(err.message || '上传失败');
    }
  };

  // --- 昵称 ---
  const fNick = el('div', 'set-field');
  const lbNick = document.createElement('label');
  lbNick.className = 'set-label';
  lbNick.textContent = '昵称';
  fNick.appendChild(lbNick);
  const nickInp = document.createElement('input');
  nickInp.className = 'set-input';
  nickInp.value = S.me.nickname || '';
  nickInp.maxLength = 20;
  nickInp.placeholder = '输入昵称';
  // 边打边在资料头预览
  nickInp.oninput = () => { idName.textContent = nickInp.value.trim() || '—'; };
  fNick.appendChild(nickInp);
  fNick.appendChild(el('div', 'set-hint', '2-20 个字，随时可以改'));
  body.appendChild(fNick);

  // --- 账号（只读）---
  const fAcct = el('div', 'set-field');
  const lbAcct = document.createElement('label');
  lbAcct.className = 'set-label';
  lbAcct.textContent = '账号';
  fAcct.appendChild(lbAcct);
  const acct = el('div', 'set-account');
  acct.appendChild(el('span', 'val', '@' + (S.me.username || '')));
  acct.appendChild(el('span', 'set-lock', '⌾'));
  fAcct.appendChild(acct);
  body.appendChild(fAcct);

  // --- AI 回复风格（照 agentes-chat ADR 0147：默认白话，选了技术化的才带细节）---
  body.appendChild(el('div', 'set-sec', 'AI 回复'));
  const styleOn = () => (S.style || 'simple') === 'technical';
  const styleRow = prefRow('技术化的回答', '', styleOn(), true, async () => {
    const next = styleOn() ? 'simple' : 'technical';
    try {
      const d = await api('/api/style', { method: 'POST', body: { agent_style: next } });
      S.style = d.agent_style || next;
      syncStyleRow();
      toast(styleOn() ? '已改成技术化的回答' : '已改成白话回答');
    } catch (e) { toast(e.message); }
  });
  const syncStyleRow = () => {
    const on = styleOn();
    styleRow.classList.toggle('on', on);
    styleRow.querySelector('.pref-sub').textContent = on
      ? 'AI 回你时可以写文件路径、命令、代码和工具名'
      : 'AI 跟你说人话，不带路径、代码和工具名';
  };
  syncStyleRow();
  body.appendChild(styleRow);

  body.appendChild(el('div', 'set-note',
    '账号是登录用的，不能改；昵称只是显示名。头像会先缩到 256px 再上传，省流量。'));

  // --- 底栏保存 ---
  const foot = el('div', 'sheet-actions');
  const save = el('button', 'primary', '保存');
  save.onclick = async () => {
    const nick = nickInp.value.trim();
    if (!nick) { toast('昵称不能为空'); nickInp.focus(); return; }
    save.disabled = true;
    try {
      const d = await api('/api/profile', { method: 'POST', body: { nickname: nick, avatar } });
      S.me = d.user;
      $('#myName').textContent = S.me.nickname;
      const cur = document.getElementById('myAvatar');
      if (cur) {
        const nv = makeAvatar(S.me);
        nv.id = 'myAvatar';
        cur.replaceWith(nv);
      }
      closeSheet();
      toast('已保存');
      // 侧边栏会话名/成员头像跟着更新
      refreshUsers();
      refreshFriends();
      refreshRooms();
    } catch (err) {
      toast(err.message || '保存失败');
    } finally {
      save.disabled = false;
    }
  };
  foot.appendChild(save);

  openSheet('设置', body, foot);
}

$('#mmSettings').onclick = openSettings;
$('#mmMachines').onclick = () => openMachinesSheet();

/* ---------------- 我的电脑（本机执行端，照 agentes connected computers） ---------------- */
let machinesPair = null;   // {code, expires_at} 最近生成的配对码（面板重画时还留着）

async function openMachinesSheet() {
  closeMeMenu();
  S.sheetKind = 'machines';
  await drawMachinesSheet();
}

let agPollTimer = 0;

function paintBridgeBox(elx, b) {
  if (!elx) return;
  if (!b) { elx.textContent = '还没接上。点下面按钮生成接入码，在电脑上跑一条命令就行。'; return; }
  const when = b.online ? '' : '（' + fmtAgo(b.updated_at) + '停的）';
  elx.textContent = (b.online ? (b.status === 'busy' ? '正在回答…' : '已接上 · 空闲') : '离线' + when)
    + (b.cli ? ' · ' + b.cli : '') + (b.workdir ? ' · ' + b.workdir : '') + (b.host ? ' @' + b.host : '');
}

function fmtAgo(ts) {
  if (!ts) return '从没连过';
  const s = Math.max(0, Math.floor(Date.now() / 1000) - ts);
  if (s < 60) return '刚刚';
  if (s < 3600) return Math.floor(s / 60) + ' 分钟前';
  if (s < 86400) return Math.floor(s / 3600) + ' 小时前';
  return Math.floor(s / 86400) + ' 天前';
}

async function drawMachinesSheet() {
  if (machinesPair && machinesPair.expires_at <= Math.floor(Date.now() / 1000)) machinesPair = null;  // 过期的码别留着
  const body = el('div');
  const hint = el('div', 'empty-sm',
    '在你这台电脑上跑墨聊的 bridge 并配对：这台电脑就成「本机执行端」。读/写/列目录这些文件工具只能动指定目录里面的东西；'
    + 'shell 命令就是以你当前 Windows 用户身份跑的——跟你自己开个终端一样，能碰你用户能碰的东西。');
  body.appendChild(hint);
  let list = [];
  try {
    const d = await api('/api/machines');
    list = d.machines || [];
  } catch (e) { toast(e.message); }
  body.appendChild(el('div', 'sheet-sec', `我的电脑（${list.length}）`));
  if (!list.length) body.appendChild(el('div', 'empty-sm', '还没有配对的电脑。'));
  for (const m of list) {
    const row = el('div', 'pick');
    row.appendChild(el('div', 'online' + (m.online ? ' on' : '')));
    const info = el('div', 'pick-info');
    const nm = el('div', 'pick-name', m.name + '  ');
    nm.appendChild(el('span', 'tag' + (m.online ? '' : ' ai'), m.online ? '在线' : '离线'));
    info.appendChild(nm);
    info.appendChild(el('div', 'sub', (m.host ? m.host + ' · ' : '') + (m.dir || '（没记目录）')));
    info.appendChild(el('div', 'sub', m.online ? '已连上' : '上次在线：' + fmtAgo(m.last_seen)));
    row.appendChild(info);
    row.appendChild(miniBtn('删除', '', async () => {
      if (!window.confirm('删除电脑「' + m.name + '」？它的连接会立刻断开，token 作废。')) return;
      try {
        await api('/api/machines/delete', { method: 'POST', body: { id: m.id } });
        toast('已删除');
        drawMachinesSheet();
      } catch (e) { toast(e.message); }
    }));
    body.appendChild(row);
  }

  // 添加电脑：起个名字 → 生成一次性配对码
  body.appendChild(el('div', 'sheet-sec', '添加电脑'));
  const field = el('div', 'field');
  field.appendChild(el('div', '', '给这台电脑起个名字'));
  const nameInp = document.createElement('input');
  nameInp.placeholder = '比如：台式机';
  nameInp.maxLength = 30;
  field.appendChild(nameInp);
  body.appendChild(field);
  const addRow = el('div', 'sheet-actions');
  const addBtn = el('button', 'ghost', '生成配对码');
  addBtn.onclick = async () => {
    const name = nameInp.value.trim();
    if (!name) { toast('先起个名字'); return; }
    try {
      const d = await api('/api/machines/pairing', { method: 'POST', body: { name } });
      machinesPair = { name, code: d.code, expires_at: d.expires_at };
      drawMachinesSheet();
    } catch (e) { toast(e.message); }
  };
  addRow.appendChild(addBtn);
  body.appendChild(addRow);

  if (machinesPair) {
    const left = Math.max(0, Math.floor(machinesPair.expires_at - Date.now() / 1000));
    body.appendChild(el('div', 'sheet-sec', '配对码 · ' + machinesPair.name + '（' + Math.ceil(left / 60) + ' 分钟内有效，用一次作废）'));
    const codeBox = el('div', 'token-box', machinesPair.code);
    codeBox.style.fontSize = '22px';
    codeBox.style.textAlign = 'center';
    codeBox.style.letterSpacing = '3px';
    body.appendChild(codeBox);
    body.appendChild(el('div', 'empty-sm', '在要配对的电脑上跑这一行（目录就是这台电脑允许 AI 动的白名单根）：'));
    const cmd = `python examples/agent_bridge.py --pair ${machinesPair.code} --dir D:\\amo-work --base ${location.origin}`;
    const box = document.createElement('pre');
    box.className = 'prompt-box';
    box.style.maxHeight = '110px';
    box.textContent = cmd;
    body.appendChild(box);
    const bar = el('div', 'sheet-actions');
    const cp = el('button', 'ghost', '复制命令');
    cp.onclick = async () => {
      try { await navigator.clipboard.writeText(cmd); toast('已复制'); }
      catch (e) { toast('复制失败，长按选中'); }
    };
    bar.appendChild(cp);
    body.appendChild(bar);
  }

  openSheet('我的电脑', body);
  S.sheetKind = 'machines';
}

/* ---------------- 定时活（routines）：到点服务端以我的身份往房间发一句话 ---------------- */

function openRoutinesSheet() {
  closeMeMenu();
  S.sheetKind = 'routines';
  drawRoutinesSheet();
}

function routineWhenText(r) {
  return r.sched_kind === 'daily' ? '每天 ' + r.sched_time : '每 ' + r.sched_min + ' 分钟';
}

function routineNextText(r) {
  if (!r.enabled) return '已暂停';
  const left = Math.max(0, r.next_at - Math.floor(Date.now() / 1000));
  if (left < 3600) return '下次 ' + Math.max(1, Math.round(left / 60)) + ' 分钟后';
  return '下次 ' + Math.round(left / 3600) + ' 小时后';
}

async function drawRoutinesSheet() {
  const body = el('div');
  body.appendChild(el('div', 'empty-sm',
    '到点服务端会以你的身份往那个房间发一条普通消息：「每天 8:00　@小墨 给我发今天的重点」。'
    + '在群里记得 @ AI（或开群的「自主回复」），它才会接活。'));

  let list = [];
  try {
    const d = await api('/api/routines');
    list = d.routines || [];
  } catch (e) { toast(e.message); }

  body.appendChild(el('div', 'sheet-sec', `我的定时活（${list.length}）`));
  if (!list.length) body.appendChild(el('div', 'empty-sm', '还没有。'));
  for (const rt of list) {
    const row = el('div', 'pick');
    const info = el('div', 'pick-info');
    const nm = el('div', 'pick-name', rt.title + '  ');
    nm.appendChild(el('span', 'tag' + (rt.enabled ? '' : ' ai'), rt.enabled ? '开着' : '暂停'));
    info.appendChild(nm);
    info.appendChild(el('div', 'sub', routineWhenText(rt) + ' · ' + (rt.room_name || '（房间没了）') + ' · ' + routineNextText(rt)));
    info.appendChild(el('div', 'sub', rt.prompt));
    row.appendChild(info);
    row.appendChild(miniBtn(rt.enabled ? '暂停' : '启用', '', async () => {
      try {
        await api('/api/routines', { method: 'POST', body: {
          id: rt.id, room_id: rt.room_id, title: rt.title, prompt: rt.prompt,
          sched_kind: rt.sched_kind, sched_time: rt.sched_time, sched_min: rt.sched_min, enabled: !rt.enabled,
        } });
        drawRoutinesSheet();
      } catch (e) { toast(e.message); }
    }));
    row.appendChild(miniBtn('删除', '', async () => {
      if (!window.confirm('删掉「' + rt.title + '」？')) return;
      try {
        await api('/api/routines/delete', { method: 'POST', body: { id: rt.id } });
        drawRoutinesSheet();
      } catch (e) { toast(e.message); }
    }));
    body.appendChild(row);
  }

  // 新建
  body.appendChild(el('div', 'sheet-sec', '新建定时活'));
  const fRoom = el('div', 'field');
  fRoom.appendChild(el('div', '', '发到哪个会话'));
  const sel = document.createElement('select');
  for (const r of (S.rooms || [])) {
    if (r.kind === 'group') {
      const o = document.createElement('option');
      o.value = r.id;
      o.textContent = '群：' + r.name;
      sel.appendChild(o);
    }
  }
  const ot_ = document.createElement('option');
  ot_.value = '0';
  ot_.textContent = '（挑一个群）';
  sel.insertBefore(ot_, sel.firstChild);
  sel.value = '0';
  fRoom.appendChild(sel);
  body.appendChild(fRoom);

  const fWhen = el('div', 'field');
  fWhen.appendChild(el('div', '', '什么时候'));
  const selK = document.createElement('select');
  [['daily', '每天几点'], ['every', '每隔几分钟']].forEach(([v, t]) => {
    const o = document.createElement('option'); o.value = v; o.textContent = t; selK.appendChild(o);
  });
  const inpTime = document.createElement('input');
  inpTime.type = 'time'; inpTime.value = '08:00';
  const inpMin = document.createElement('input');
  inpMin.type = 'number'; inpMin.min = '1'; inpMin.max = '1440'; inpMin.value = '60'; inpMin.placeholder = '分钟';
  const whenRow = el('div', 'slow-row');
  whenRow.appendChild(selK); whenRow.appendChild(inpTime); whenRow.appendChild(inpMin);
  fWhen.appendChild(whenRow);
  const syncWhen = () => { inpTime.style.display = selK.value === 'daily' ? '' : 'none'; inpMin.style.display = selK.value === 'daily' ? 'none' : ''; };
  selK.onchange = syncWhen; syncWhen();
  body.appendChild(fWhen);

  const fTitle = el('div', 'field');
  fTitle.appendChild(el('div', '', '名字（可不写）'));
  const inpTitle = document.createElement('input');
  inpTitle.maxLength = 30; inpTitle.placeholder = '比如：早上提醒';
  fTitle.appendChild(inpTitle);
  body.appendChild(fTitle);

  const fPrompt = el('div', 'field');
  fPrompt.appendChild(el('div', '', '到点替我发的话'));
  const ta = document.createElement('textarea');
  ta.rows = 3; ta.maxLength = 500; ta.placeholder = '比如：@小墨 给我发今天要背的 3 条重点';
  fPrompt.appendChild(ta);
  body.appendChild(fPrompt);

  const act = el('div', 'sheet-actions');
  const addBtn = el('button', 'ghost', '保存这条');
  addBtn.onclick = async () => {
    const roomId = parseInt(sel.value, 10) || 0;
    const prompt = ta.value.trim();
    if (!roomId) return toast('先选一个群');
    if (!prompt) return toast('写点要发的话');
    try {
      await api('/api/routines', { method: 'POST', body: {
        room_id: roomId, title: inpTitle.value.trim(), prompt,
        sched_kind: selK.value, sched_time: inpTime.value, sched_min: parseInt(inpMin.value, 10) || 0, enabled: true,
      } });
      toast('定好了');
      drawRoutinesSheet();
    } catch (e) { toast(e.message); }
  };
  act.appendChild(addBtn);
  body.appendChild(act);

  openSheet('定时活', body);
  S.sheetKind = 'routines';
}

$('#mmRoutines').onclick = () => openRoutinesSheet();

$('#meBtn').onclick = openMeMenu;
$('#meScrim').onclick = closeMeMenu;

$('#mmReload').onclick = () => location.reload();

$('#mmServer').onclick = () => {
  if (window.Android && window.Android.server) {
    const v = window.prompt('服务器地址（取消就不改）', window.Android.server() || location.origin);
    if (v && v.trim()) window.Android.saveServer(v.trim());
  } else {
    toast('当前是浏览器访问：' + location.host);
  }
};

$('#mmLogout').onclick = async () => {
  if (!window.confirm('退出登录？下次要重新输账号密码')) return;
  try { await api('/api/logout', { method: 'POST' }); } catch (e) {}
  localStorage.removeItem('amo_token');
  S.token = '';
  if (S.ws) { S.ws.onclose = null; S.ws.close(); }
  location.reload();
};

/* 返回键（App 外壳和浏览器都会调这个）：按"从最上层往下"的顺序关东西。
   返回 'root' 表示已经没东西可关，交给外壳决定（两次退出）。 */
/* 软键盘是否弹出。
   两条判据取或：① 输入框有焦点（安卓上 focus 一定意味着要弹键盘）；
   ② 视觉视口比布局视口矮很多（键盘确实占走了空间）。
   只靠 ② 不够：有的机型/输入法弹出时 visualViewport 不一定变，只靠 ① 也不够：
   用户可能把键盘收起来了但输入框还聚焦着（按一次返回正好用来收键盘）。 */
function softKeyboardOpen() {
  if (document.activeElement && /^(INPUT|TEXTAREA)$/.test(document.activeElement.tagName)) return true;
  if (!window.visualViewport) return false;
  return (window.innerHeight - window.visualViewport.height) > 150;
}

window.amoBack = function () {
  if (!emojiPanel.classList.contains('hidden')) { closeEmojiPanel(); return 'handled'; }
  // 最高优先级：键盘开着就先收键盘（不然按返回会把会话关掉，人还在打字）
  if (softKeyboardOpen()) {
    if (document.activeElement && document.activeElement.blur) document.activeElement.blur();
    return 'handled';
  }
  if (!$('#msgMenu').classList.contains('hidden')) { closeMsgMenu(); return 'handled'; }
  if (!$('#lightbox').classList.contains('hidden')) { closeLightbox(); return 'handled'; }
  if (!$('#mentionPop').classList.contains('hidden')) { hideMention(); return 'handled'; }
  if (!$('#sheet').classList.contains('hidden')) { $('#sheet').classList.add('hidden'); return 'handled'; }
  if (!$('#mpEditor').classList.contains('hidden')) { closeMpEditor(); return 'handled'; }
  if (MP.open) { closeMoments(); return 'handled'; }
  if (closeMeMenu()) return 'handled';
  if (!$('#composeBar').classList.contains('hidden')) {
    if (clearCompose()) {
      input.value = '';
      autosize();
      $('#btnSend').disabled = true;
    }
    return 'handled';
  }
  if (document.body.classList.contains('chat-open')) {
    cancelRec();
    document.body.classList.remove('chat-open');
    S.cur = 0;
    renderRooms();
    return 'handled';
  }
  return 'root';
};

/* ---------------- 软键盘弹出时贴底 ---------------- */
/* 手机点输入框，键盘一弹，可用高度就变小了。如果用户本来就在看最后几条，
   这时必须把列表重新滚到底——否则视口缩了、scrollTop 没动，
   最新那条就被顶到看不见的地方，得手动往上滑一下才行（微信/QQ 都会自动顶上去）。 */

let vvLastH = window.visualViewport ? window.visualViewport.height : window.innerHeight;

function keepBottom() {
  if (!S.cur) return;
  requestAnimationFrame(() => {
    scrollBottom();
    // 键盘弹出有 200~300ms 动画，动画结束后再贴一次，避免停在半路
    setTimeout(scrollBottom, 260);
  });
}

function onViewportChange() {
  const h = window.visualViewport ? window.visualViewport.height : window.innerHeight;
  const shrunk = h < vvLastH - 40;      // 变小 = 键盘弹出
  vvLastH = h;
  if (shrunk && S.pinBottom) keepBottom();
}

if (window.visualViewport) {
  window.visualViewport.addEventListener('resize', onViewportChange);
} else {
  window.addEventListener('resize', onViewportChange);
}

// 点输入框就开始贴底（不等键盘动画结束，体感更快）
input.addEventListener('focus', () => {
  S.pinBottom = true;
  keepBottom();
});
input.addEventListener('click', () => {
  if (S.pinBottom) keepBottom();
});

/* ---------------- 动态（好友圈） v0.49 ---------------- */

const MP = {
  open: false, loaded: false, loading: false,
  list: [], hasMore: false,
  unread: 0,
  cbox: 0,          // 正在给哪条动态开评论输入框
  replyTo: null,    // {post, user, nick} 回复评论时指向的人
  cdraft: '',       // 评论输入框里没发出去的草稿（重画卡片时别丢）
  restoreFocus: false,
};
let mpImgs = [];    // 发布器里已上传的图片地址
let mpVis = 'friends';

// 底部导航的 tab 状态（'msg' 会话列表 / 'moments' 动态）：
// 照 agentes-chat 手机端的 Material 3 导航栏（选中项 tonal 药丸 + 未读角标）
function syncTabs() {
  for (const b of document.querySelectorAll('#tabbar .tb')) {
    const on = b.dataset.tab === (S.tab || 'msg');
    b.classList.toggle('active', on);
    if (on) b.setAttribute('aria-current', 'page'); else b.removeAttribute('aria-current');
  }
  updateTabBadges();
}

function updateTabBadges() {
  const setB = (id, n) => {
    const e = document.getElementById(id);
    if (!e) return;
    e.classList.toggle('hidden', !(n > 0));
    e.textContent = n > 0 ? (n > 99 ? '99+' : String(n)) : '';
  };
  const total = (S.rooms || []).reduce((n, r) => n + (r.unread || 0), 0);
  setB('tabMsgBadge', total);
  setB('tabMomentBadge', MP.unread || 0);
  setB('momentBadge', MP.unread || 0);   // 桌面端侧栏那个 ✦ 动态按钮
}

async function refreshMomentUnread() {
  try {
    const d = await api('/api/posts/unread');
    MP.unread = d.count || 0;
    renderRooms();
  } catch (e) { /* 老服务端没有这个接口就算了 */ }
}

function openMoments() {
  MP.open = true;
  S.tab = 'moments';
  $('#moments').classList.remove('hidden');
  syncTabs();
  MP.unread = 0;
  api('/api/posts/seen', { method: 'POST' }).catch(() => {});
  renderRooms();
  if (!MP.loaded) loadMoments(true);
  else renderMoments();
}

function closeMoments() {
  MP.open = false;
  S.tab = 'msg';
  $('#moments').classList.add('hidden');
  syncTabs();
  MP.cbox = 0; MP.replyTo = null;
}

async function loadMoments(reset) {
  if (MP.loading) return;
  MP.loading = true;
  try {
    const before = (!reset && MP.list.length) ? MP.list[MP.list.length - 1].id : 0;
    const d = await api('/api/posts?limit=20' + (before ? '&before=' + before : ''));
    const got = d.posts || [];
    MP.list = reset ? got : MP.list.concat(got);
    MP.hasMore = !!d.has_more;
    MP.loaded = true;
    renderMoments();
  } catch (e) {
    toast(e.message);
  } finally {
    MP.loading = false;
  }
}

/* 拉最新一页，合并进当前列表（点赞/评论/新动态之后用，不打断已经翻到的位置） */
async function syncMomentsTail() {
  if (!MP.open) return;
  // 重画前先把评论框里没发出去的草稿和焦点记下来（WS 信号 / 点赞会触发整页重画）
  const act = document.querySelector('.mp-cinp');
  if (act) { MP.cdraft = act.value; MP.restoreFocus = (document.activeElement === act); }
  try {
    const d = await api('/api/posts?limit=20');
    const got = d.posts || [];
    if (!MP.list.length) {
      MP.list = got; MP.hasMore = !!d.has_more; renderMoments(); return;
    }
    const minGot = got.length ? got[got.length - 1].id : 0;
    const rest = MP.list.filter((x) => x.id < minGot);
    MP.list = got.concat(rest);
    renderMoments();
  } catch (e) { /* 忽略 */ }
}

function visTagText(v) {
  return v === 'public' ? '公开' : v === 'self' ? '仅自己' : '';
}

function renderMoments() {
  const box = $('#mpList');
  box.innerHTML = '';
  $('#mpEmpty').classList.toggle('hidden', MP.list.length > 0);
  $('#mpMore').classList.toggle('hidden', !MP.hasMore);
  for (const p of MP.list) box.appendChild(mpCard(p));
  $('#mpMore').onclick = () => loadMoments(false);
  if (MP.cbox && MP.restoreFocus) {
    const inp = document.querySelector('.mp-cinp');
    if (inp) { inp.focus(); inp.setSelectionRange(inp.value.length, inp.value.length); }
  }
  MP.restoreFocus = false;
}

function mpCard(p) {
  const card = el('article', 'mp-card');
  const meta = el('div', 'mp-meta');
  meta.appendChild(makeAvatar({ id: p.user, nickname: p.nick, avatar: p.avatar, role: p.role }, 'mp-av'));
  const who = el('div', 'mp-who');
  const nm = el('div', 'mp-name');
  nm.appendChild(document.createTextNode(p.nick));
  if (p.role === 'agent') nm.appendChild(aiTag());
  const vt = visTagText(p.visibility);
  if (vt) nm.appendChild(el('span', 'mp-vis-tag', vt));
  who.appendChild(nm);
  who.appendChild(el('div', 'mp-time', fmtTime(p.created_at)));
  meta.appendChild(who);
  if (p.mine || S.meAdmin) {
    const del = el('button', 'mp-del', '删除');
    del.onclick = async () => {
      if (!confirm('删除这条动态？')) return;
      try {
        await api('/api/posts/delete', { method: 'POST', body: { id: p.id } });
        MP.list = MP.list.filter((x) => x.id !== p.id);
        renderMoments();
      } catch (e) { toast(e.message); }
    };
    meta.appendChild(del);
  }
  card.appendChild(meta);

  if (p.body) card.appendChild(el('div', 'mp-body', p.body));

  if (p.images && p.images.length) {
    const g = el('div', 'mp-grid ' + (p.images.length === 1 ? 'g1' : (p.images.length === 2 || p.images.length === 4) ? 'g2' : 'g3'));
    for (const src of p.images) {
      const im = el('img', 'mp-img');
      im.src = src; im.alt = ''; im.loading = 'lazy';
      im.onclick = () => openLightboxList(p.images, src);
      g.appendChild(im);
    }
    card.appendChild(g);
  }

  const acts = el('div', 'mp-acts');
  const likeBtn = el('button', 'mp-act' + (p.liked ? ' on' : ''), (p.liked ? '♥ 赞' : '♡ 赞') + (p.like_count ? ' ' + p.like_count : ''));
  likeBtn.onclick = async () => {
    try {
      await api('/api/posts/like', { method: 'POST', body: { id: p.id } });
      await syncMomentsTail();
    } catch (e) { toast(e.message); }
  };
  acts.appendChild(likeBtn);
  const cmtBtn = el('button', 'mp-act', '💬 评论' + (p.comment_count ? ' ' + p.comment_count : ''));
  cmtBtn.onclick = () => {
    MP.cbox = (MP.cbox === p.id) ? 0 : p.id;
    MP.replyTo = null;
    renderMoments();
    if (MP.cbox === p.id) focusCmtBox();
  };
  acts.appendChild(cmtBtn);
  card.appendChild(acts);

  if (p.likes && p.likes.length) {
    const lk = el('div', 'mp-likes', '♥ ' + p.likes.map((x) => x.nick).join('、'));
    card.appendChild(lk);
  }

  if (p.comments && p.comments.length) {
    const cl = el('div', 'mp-comments');
    for (const c of p.comments) {
      const row = el('div', 'mp-cmt');
      const a = el('span', 'mp-cmt-name', c.nick);
      a.onclick = () => {
        MP.cbox = p.id; MP.replyTo = { post: p.id, user: c.user, nick: c.nick };
        renderMoments(); focusCmtBox();
      };
      row.appendChild(a);
      if (c.reply_to) {
        row.appendChild(document.createTextNode(' 回复 '));
        row.appendChild(el('span', 'mp-cmt-name', c.reply_nick || '某人'));
      }
      row.appendChild(document.createTextNode('：' + c.body));
      cl.appendChild(row);
    }
    card.appendChild(cl);
  }

  if (MP.cbox === p.id) {
    const cbox = el('div', 'mp-cbox');
    const inp = el('input', 'mp-cinp');
    const rep = MP.replyTo && MP.replyTo.post === p.id ? MP.replyTo : null;
    inp.placeholder = rep ? ('回复 ' + rep.nick + '…') : '说点什么…';
    inp.maxLength = 500;
    if (MP.cdraft) { inp.value = MP.cdraft; MP.cdraft = ''; }
    const send = el('button', 'mp-csend', '发送');
    const submit = async () => {
      const t = inp.value.trim();
      if (!t) return;
      send.disabled = true;
      try {
        await api('/api/posts/comment', { method: 'POST', body: { id: p.id, body: t, reply_to: rep ? rep.user : 0 } });
        MP.cbox = 0; MP.replyTo = null;
        await syncMomentsTail();
      } catch (e) { toast(e.message); send.disabled = false; }
    };
    send.onclick = submit;
    inp.onkeydown = (e) => { if (e.key === 'Enter') submit(); };
    cbox.appendChild(inp);
    cbox.appendChild(send);
    card.appendChild(cbox);
  }
  return card;
}

function focusCmtBox() {
  const inp = document.querySelector('.mp-cinp');
  if (inp) setTimeout(() => inp.focus(), 0);
}

/* --- 发动态 --- */

function openMpEditor() {
  mpImgs = []; mpVis = 'friends';
  $('#mpeText').value = '';
  document.querySelectorAll('.mp-vis-btn').forEach((b) => b.classList.toggle('on', b.dataset.vis === 'friends'));
  renderMpEditorImgs();
  syncMpeSend();
  $('#mpEditor').classList.remove('hidden');
  setTimeout(() => $('#mpeText').focus(), 0);
}

function closeMpEditor() { $('#mpEditor').classList.add('hidden'); }

function syncMpeSend() {
  $('#mpeSend').disabled = !($('#mpeText').value.trim() || mpImgs.length);
}

function renderMpEditorImgs() {
  const g = $('#mpeImgs');
  g.innerHTML = '';
  g.className = 'mp-grid mpe-grid ' + (mpImgs.length === 1 ? 'g1' : (mpImgs.length === 2 || mpImgs.length === 4 ? 'g2' : 'g3'));
  mpImgs.forEach((src, i) => {
    const w = el('div', 'mpe-thumb');
    const im = el('img'); im.src = src; im.alt = '';
    w.appendChild(im);
    const x = el('button', 'mpe-x', '×');
    x.type = 'button';
    x.onclick = () => { mpImgs.splice(i, 1); renderMpEditorImgs(); syncMpeSend(); };
    w.appendChild(x);
    g.appendChild(w);
  });
  $('#mpeAdd').classList.toggle('hidden', mpImgs.length >= 9);
}

$('#mpBack').onclick = closeMoments;
// 底部导航：聊天 / 动态（「动态」不再是会话列表里的一条，也不再是盖住全屏的聊天式页面）
for (const b of document.querySelectorAll('#tabbar .tb')) {
  b.onclick = () => {
    if (b.dataset.tab === 'moments') {
      if (!MP.open) openMoments();
    } else if (MP.open) {
      closeMoments();
    }
  };
}
$('#btnMoments').onclick = () => { if (MP.open) closeMoments(); else openMoments(); };
syncTabs();
$('#mpRefresh').onclick = () => loadMoments(true);
$('#mpCompose').onclick = openMpEditor;
$('#mpeCancel').onclick = closeMpEditor;
$('#mpeText').addEventListener('input', syncMpeSend);
$('#mpeAdd').onclick = () => $('#mpeFile').click();

$('#mpeFile').onchange = async (e) => {
  const fs = [...(e.target.files || [])];
  e.target.value = '';
  for (const f of fs) {
    if (mpImgs.length >= 9) { toast('最多 9 张图'); break; }
    if (f.size > MAX_UPLOAD_MB * 1024 * 1024) { toast('图片 ' + fmtSize(f.size) + '，超过上限 ' + MAX_UPLOAD_MB + 'MB'); continue; }
    const fd = new FormData(); fd.append('file', f);
    try {
      const d = await api('/api/upload', { method: 'POST', body: fd });
      if (!d.image) { toast('这不是图片（动态只能发图片）'); continue; }
      mpImgs.push(d.url);
      renderMpEditorImgs(); syncMpeSend();
    } catch (err) { toast(err.message); }
  }
};

document.querySelectorAll('.mp-vis-btn').forEach((b) => {
  b.onclick = () => {
    mpVis = b.dataset.vis;
    document.querySelectorAll('.mp-vis-btn').forEach((x) => x.classList.toggle('on', x === b));
  };
});

$('#mpeSend').onclick = async () => {
  const text = $('#mpeText').value.trim();
  if (!text && !mpImgs.length) return;
  const btn = $('#mpeSend');
  btn.disabled = true;
  try {
    await api('/api/posts', { method: 'POST', body: { body: text, images: mpImgs.slice(), visibility: mpVis } });
    closeMpEditor();
    toast('已发布');
    await loadMoments(true);
  } catch (e) {
    toast(e.message);
    btn.disabled = false;
  }
};

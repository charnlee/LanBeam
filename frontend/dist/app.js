(() => {
  'use strict';
  const $ = (id) => document.getElementById(id);
  const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  const isMac = navigator.userAgent.includes('Mac');
  const MOD = isMac ? '⌘' : 'Ctrl';
  const MAX_MSGS = 300;

  let api, rt;
  // 持久化的数据：已知设备、每台设备的记录、未读数
  // 以设备 ID 为键的表都用无原型对象，避免 "__proto__"、"constructor" 之类的键出问题
  const dict = (o) => Object.assign(Object.create(null), o && typeof o === 'object' ? o : {});
  let store = { peers: dict(), chats: dict(), unread: dict() };
  // 运行时状态
  const live = { me: null, online: new Map(), selected: null, speeds: {}, offers: [], pendingPaths: {} };

  // ============ 工具 ============
  function fmtSize(n) {
    n = n || 0;
    if (n < 1024) return n + ' B';
    const u = ['KB', 'MB', 'GB', 'TB'];
    let i = -1;
    do { n /= 1024; i++; } while (n >= 1024 && i < u.length - 1);
    return n.toFixed(n < 10 ? 1 : 0) + ' ' + u[i];
  }
  function fmtDur(s) {
    if (!isFinite(s) || s < 0) return '';
    if (s < 60) return Math.max(1, Math.round(s)) + ' 秒';
    if (s < 3600) return Math.round(s / 60) + ' 分钟';
    return (s / 3600).toFixed(1) + ' 小时';
  }
  const pad = (n) => String(n).padStart(2, '0');
  const sameDay = (a, b) => new Date(a).toDateString() === new Date(b).toDateString();
  const hhmm = (t) => { const d = new Date(t); return pad(d.getHours()) + ':' + pad(d.getMinutes()); };
  function dayLabel(t) {
    const now = Date.now();
    if (sameDay(t, now)) return '今天';
    if (sameDay(t, now - 864e5)) return '昨天';
    const d = new Date(t);
    return (d.getFullYear() === new Date().getFullYear() ? '' : d.getFullYear() + '年') + (d.getMonth() + 1) + '月' + d.getDate() + '日';
  }
  function shortTime(t) {
    if (sameDay(t, Date.now())) return hhmm(t);
    if (sameDay(t, Date.now() - 864e5)) return '昨天';
    const d = new Date(t);
    return (d.getMonth() + 1) + '/' + d.getDate();
  }
  const uid = () => Date.now().toString(36) + Math.random().toString(36).slice(2, 8);
  const errMsg = (e) => (typeof e === 'string' ? e : (e && e.message) || '操作失败');

  let toastTimer;
  function toast(msg, isErr) {
    const t = $('toast');
    t.textContent = msg;
    t.className = 'toast show' + (isErr ? ' err' : '');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => (t.className = 'toast'), isErr ? 3200 : 2200);
  }

  // 头像颜色由设备 ID 决定，保证同一设备颜色稳定
  const COLORS = ['#3b82f6', '#8b5cf6', '#ec4899', '#f97316', '#10b981', '#06b6d4', '#6366f1', '#e11d48', '#0ea5e9', '#84cc16'];
  function colorOf(id) {
    let h = 0;
    for (const c of String(id)) h = (h * 31 + c.charCodeAt(0)) >>> 0;
    return COLORS[h % COLORS.length];
  }
  const OS_SVG = {
    darwin: '<svg viewBox="0 0 24 24"><rect x="4" y="5" width="16" height="11" rx="1.5"/><path d="M2 19h20"/></svg>',
    windows: '<svg viewBox="0 0 24 24"><rect x="3" y="4" width="18" height="12" rx="1.5"/><path d="M8 20h8M12 16v4"/></svg>',
    linux: '<svg viewBox="0 0 24 24"><path d="M4 17l6-5-6-5M12 19h8"/></svg>',
  };
  const OS_NAME = { darwin: 'macOS', windows: 'Windows', linux: 'Linux' };
  function avatarHTML(p, extraClass = '') {
    const name = (p && p.name) || '?';
    const ch = [...name.trim()][0] || '?';
    return `<div class="avatar ${extraClass}" style="background:${colorOf(p && p.id)}">${esc(ch.toUpperCase())}${p && p.os ? `<span class="os">${OS_SVG[p.os] || OS_SVG.linux}</span>` : ''}</div>`;
  }
  function setAvatar(el, p, off) {
    el.outerHTML = avatarHTML(p, off ? 'off' : '').replace('class="avatar', `id="${el.id}" class="avatar`);
  }

  // 文件图标
  const FILE_KINDS = [
    [/^(png|jpe?g|gif|webp|heic|heif|bmp|svg|tiff?|ico|raw)$/, '#10b981'],
    [/^(mp4|mov|mkv|avi|webm|wmv|flv|m4v)$/, '#8b5cf6'],
    [/^(mp3|wav|flac|m4a|aac|ogg|wma)$/, '#ec4899'],
    [/^(zip|rar|7z|tar|gz|tgz|bz2|xz|dmg|iso|pkg|exe|msi|apk)$/, '#f59e0b'],
    [/^pdf$/, '#ef4444'],
    [/^(docx?|txt|md|rtf|pages|odt)$/, '#3b82f6'],
    [/^(xlsx?|csv|numbers|ods)$/, '#16a34a'],
    [/^(pptx?|key|odp)$/, '#f97316'],
    [/^(js|ts|go|py|java|c|cpp|h|rs|html|css|json|xml|ya?ml|sh|sql)$/, '#64748b'],
  ];
  function fileIcon(title, count) {
    const m = /\.([a-z0-9]{1,8})$/i.exec(title || '');
    if (count > 1 || !m) {
      return `<div class="ficon" style="background:#f59e0b"><svg viewBox="0 0 24 24"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/></svg></div>`;
    }
    const ext = m[1].toLowerCase();
    const kind = FILE_KINDS.find(([re]) => re.test(ext));
    return `<div class="ficon" style="background:${kind ? kind[1] : '#94a3b8'}">${esc(ext.slice(0, 4).toUpperCase())}</div>`;
  }

  // 可以直接打开的类型，与后端 safeExt 白名单一致；其它类型只提供“在文件夹中显示”
  const SAFE_OPEN = /\.(pdf|txt|md|rtf|csv|log|docx?|xlsx?|pptx?|odt|ods|odp|pages|numbers|key|epub|png|jpe?g|gif|webp|heic|heif|bmp|tiff?|avif|mp3|wav|flac|m4a|aac|ogg|opus|mp4|mov|m4v|mkv|avi|webm|wmv|zip)$/i;

  // 文本中的链接变成可点击
  const URL_RE = /\bhttps?:\/\/[^\s<>"'，。；、）】」]+/g;
  function linkify(text) {
    let out = '', last = 0;
    for (const m of text.matchAll(URL_RE)) {
      out += esc(text.slice(last, m.index)) + `<a data-url="${esc(m[0])}">${esc(m[0])}</a>`;
      last = m.index + m[0].length;
    }
    return out + esc(text.slice(last));
  }

  // ============ 持久化 ============
  let saveTimer;
  function save() {
    clearTimeout(saveTimer);
    saveTimer = setTimeout(() => api.SaveHistory(JSON.stringify(store)).catch(() => {}), 600);
  }
  function loadStore(raw) {
    try {
      const s = JSON.parse(raw);
      if (s && typeof s === 'object') store = { peers: dict(s.peers), chats: dict(s.chats), unread: dict(s.unread) };
    } catch { /* 记录损坏时从空开始 */ }
    // 上次退出时还在进行的传输已经无法继续
    for (const list of Object.values(store.chats)) {
      for (const m of list) {
        if (m.type === 'file' && m.t && (m.t.status === 'running' || m.t.status === 'waiting')) {
          m.t.status = 'error';
          m.t.error = '已中断';
        }
        if (m.type === 'text' && m.status === 'sending') m.status = 'failed';
      }
    }
  }

  const chatOf = (pid) => (store.chats[pid] ||= []);
  const findMsg = (pid, mid) => (store.chats[pid] || []).find((m) => m.id === mid);
  function findTransfer(tid) {
    for (const [pid, list] of Object.entries(store.chats)) {
      const m = list.find((x) => x.type === 'file' && x.t && x.t.id === tid);
      if (m) return [pid, m];
    }
    return [null, null];
  }
  const peerInfo = (pid) => live.online.get(pid) || store.peers[pid] || { id: pid, name: '未知设备' };
  const isOnline = (pid) => live.online.has(pid);
  const visibleNow = (pid) => pid === live.selected && document.hasFocus();

  function addMsg(pid, m) {
    m.id ||= uid();
    m.time ||= Date.now();
    const list = chatOf(pid);
    list.push(m);
    if (list.length > MAX_MSGS) list.splice(0, list.length - MAX_MSGS);
    if (m.dir === 'in' && !visibleNow(pid)) store.unread[pid] = (store.unread[pid] || 0) + 1;
    save();
    if (pid === live.selected) appendMsgEl(pid, m);
    renderPeers();
    return m;
  }

  // ============ 侧栏：设备列表 ============
  function lastActivity(pid) {
    const list = store.chats[pid];
    return list && list.length ? list[list.length - 1].time : 0;
  }
  function preview(pid) {
    const list = store.chats[pid];
    const p = peerInfo(pid);
    if (!list || !list.length) return isOnline(pid) ? p.ip || '' : '离线';
    const m = list[list.length - 1];
    const arrow = m.dir === 'out' ? '你：' : '';
    if (m.type === 'text') return arrow + m.text.replace(/\s+/g, ' ').slice(0, 60);
    return arrow + '[文件] ' + (m.t ? m.t.title : '');
  }

  function renderPeers() {
    const online = [...live.online.keys()];
    const offline = Object.keys(store.chats).filter((id) => !live.online.has(id) && store.chats[id].length && store.peers[id]);
    const byRecent = (a, b) => lastActivity(b) - lastActivity(a) || peerInfo(a).name.localeCompare(peerInfo(b).name);
    online.sort(byRecent);
    offline.sort(byRecent);
    $('peer-count').textContent = online.length;
    $('peers-empty').hidden = online.length + offline.length > 0;

    const item = (pid, on) => {
      const p = peerInfo(pid);
      const n = store.unread[pid] || 0;
      const t = lastActivity(pid);
      return `<li class="peer ${pid === live.selected ? 'active' : ''} ${on ? '' : 'offline'}" data-id="${esc(pid)}">
        ${avatarHTML(p, on ? '' : 'off')}
        <div class="peer-info">
          <div class="peer-line"><span class="peer-name">${esc(p.name)}</span>${t ? `<span class="peer-time">${shortTime(t)}</span>` : ''}</div>
          <div class="peer-line"><span class="peer-preview">${esc(preview(pid))}</span>${n ? `<span class="badge">${n > 99 ? '99+' : n}</span>` : ''}</div>
        </div>
        ${p.manual ? `<button class="icon-btn sm peer-del" data-del="${esc(pid)}" title="移除手动添加的设备"><svg viewBox="0 0 24 24"><path d="M6 6l12 12M18 6L6 18"/></svg></button>` : ''}
      </li>`;
    };
    $('peers').innerHTML = online.map((id) => item(id, true)).join('') +
      (offline.length ? `<li class="peer-group">离线设备</li>` + offline.map((id) => item(id, false)).join('') : '');
    updateBadge();
  }

  function updateBadge() {
    const total = Object.values(store.unread).reduce((a, b) => a + b, 0);
    document.title = total ? `(${total}) LanBeam 邻传` : 'LanBeam 邻传';
  }

  function select(pid) {
    if (live.selected !== pid) {
      live.selected = pid;
      $('text').value = drafts[pid] || '';
      autoGrow();
    }
    if (store.unread[pid]) { delete store.unread[pid]; save(); }
    renderPeers();
    renderChat();
    if (pid && isOnline(pid)) $('text').focus();
  }

  $('peers').addEventListener('click', (e) => {
    const del = e.target.closest('[data-del]');
    if (del) { e.stopPropagation(); api.RemovePeer(del.dataset.del); return; }
    const li = e.target.closest('.peer');
    if (li) select(li.dataset.id);
  });

  $('add-toggle').addEventListener('click', () => {
    const f = $('add-form');
    f.hidden = !f.hidden;
    if (!f.hidden) $('add-ip').focus();
  });
  $('add-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const v = $('add-ip').value.trim();
    if (!v) return;
    const btn = e.submitter || $('add-form').querySelector('button');
    btn.disabled = true;
    try {
      const p = await api.AddPeer(v);
      $('add-ip').value = '';
      $('add-form').hidden = true;
      live.online.set(p.id, { ...p, manual: true });
      rememberPeer(p);
      select(p.id);
      toast('已添加 ' + p.name);
    } catch (err) {
      toast(errMsg(err), true);
    } finally {
      btn.disabled = false;
    }
  });

  // ============ 本机信息 ============
  function renderMe() {
    const s = live.me;
    const me = { id: s.config.id, name: s.config.name };
    setAvatar($('me-avatar'), me);
    $('me-name').textContent = s.config.name || '本机';
    const ips = s.ips.length ? s.ips : [];
    const port = s.port && s.port !== 45678 ? ':' + s.port : '';
    $('me-ip').textContent = ips.length ? ips[0] + port + (ips.length > 1 ? ` 等 ${ips.length} 个` : '') : '未连接网络';
    $('me-ip').title = ips.length ? '点击复制：' + ips.map((ip) => ip + port).join('、') : '';
    $('ip-chips').innerHTML = ips.length
      ? ips.map((ip) => `<button class="chip" data-copy="${esc(ip + port)}" title="点击复制">${esc(ip + port)}</button>`).join('')
      : '<span>本机当前没有连接网络</span>';
    $('version').textContent = 'LanBeam v' + s.version;
  }
  $('me-ip').addEventListener('click', () => {
    const s = live.me;
    if (!s.ips.length) return;
    const port = s.port && s.port !== 45678 ? ':' + s.port : '';
    copy(s.ips[0] + port, '已复制本机 IP');
  });
  $('ip-chips').addEventListener('click', (e) => {
    const b = e.target.closest('[data-copy]');
    if (b) copy(b.dataset.copy, '已复制本机 IP');
  });
  async function copy(text, msg) {
    await rt.ClipboardSetText(text);
    toast(msg || '已复制');
  }

  // ============ 对话区 ============
  function renderChat() {
    const pid = live.selected;
    $('welcome').hidden = !!pid;
    $('chat').hidden = !pid;
    if (!pid) {
      const any = live.online.size > 0;
      $('welcome-title').textContent = any ? '选择一台设备开始传输' : '正在寻找附近的设备';
      $('welcome-desc').textContent = any
        ? '点击左侧的设备，发送文本或文件；也可以把文件直接拖到某台设备上。'
        : '在另一台电脑上打开 LanBeam，连接同一个 Wi-Fi 或局域网，它就会出现在左侧。';
      return;
    }
    renderChatHead();
    const list = store.chats[pid] || [];
    const box = $('messages');
    if (!list.length) {
      box.innerHTML = `<div class="chat-empty"><svg viewBox="0 0 24 24"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/></svg><div>还没有记录</div><div>输入文本，或把文件拖进来开始传输</div></div>`;
    } else {
      let html = '', prev = null;
      for (const m of list) {
        if (!prev || !sameDay(prev.time, m.time)) html += `<div class="day">${dayLabel(m.time)}</div>`;
        html += msgEl(m, prev);
        prev = m;
      }
      box.innerHTML = html;
    }
    box.scrollTop = box.scrollHeight;
  }

  function renderChatHead() {
    const pid = live.selected;
    if (!pid) return;
    const p = peerInfo(pid);
    const on = isOnline(pid);
    setAvatar($('chat-avatar'), p, !on);
    $('chat-name').textContent = p.name;
    $('chat-sub').innerHTML = on
      ? `<span class="dot on"></span>在线 · ${esc(p.ip)}${p.port && p.port !== 45678 ? ':' + Number(p.port) : ''}${OS_NAME[p.os] ? ' · ' + OS_NAME[p.os] : ''}`
      : `<span class="dot"></span>离线${p.ip ? ' · 上次 ' + esc(p.ip) : ''}`;
    $('composer').classList.toggle('disabled', !on);
    $('offline-bar').hidden = on;
    updateSendBtn();
  }

  function appendMsgEl(pid, m) {
    const box = $('messages');
    const nearBottom = box.scrollHeight - box.scrollTop - box.clientHeight < 120;
    const list = store.chats[pid];
    const prev = list.length > 1 ? list[list.length - 2] : null;
    const empty = box.querySelector('.chat-empty');
    if (empty) empty.remove();
    let html = '';
    if (!prev || !sameDay(prev.time, m.time)) html += `<div class="day">${dayLabel(m.time)}</div>`;
    box.insertAdjacentHTML('beforeend', html + msgEl(m, prev));
    if (nearBottom || m.dir === 'out') box.scrollTop = box.scrollHeight;
  }

  function patchMsg(pid, m) {
    if (pid !== live.selected) return;
    const el = document.querySelector(`.msg[data-mid="${m.id}"]`);
    if (!el) return;
    const list = store.chats[pid] || [];
    const i = list.indexOf(m);
    el.outerHTML = msgEl(m, i > 0 ? list[i - 1] : null);
  }

  // 同一方向、5 分钟内的连续消息合并显示时间
  const grouped = (m, prev) => !!prev && prev.dir === m.dir && sameDay(prev.time, m.time) && m.time - prev.time < 5 * 60e3;
  function msgEl(m, prev) {
    const g = grouped(m, prev);
    return m.type === 'file' ? fileMsgEl(m, g) : textMsgEl(m, g);
  }

  function textMsgEl(m, g) {
    let meta = hhmm(m.time);
    if (m.dir === 'in' && m.copied) meta += ' · 已复制到剪贴板';
    if (m.status === 'sending') meta += ' · 发送中…';
    if (m.status === 'failed') meta += ` · <span class="err">发送失败${m.error ? '：' + esc(m.error) : ''}</span>`;
    const showMeta = !g || m.status === 'sending' || m.status === 'failed';
    const actions = [`<button class="mini" data-act="copy"><svg viewBox="0 0 24 24"><rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V5a2 2 0 0 1 2-2h8"/></svg>复制</button>`];
    if (m.status === 'failed') actions.unshift(`<button class="mini warn" data-act="retry">重试</button>`);
    if (m.dir === 'out' && m.status !== 'sending') actions.push(`<button class="mini" data-act="edit">编辑</button>`);
    return `<div class="msg ${m.dir} ${m.status || ''} ${g ? 'grouped' : ''}" data-mid="${m.id}">
      ${showMeta ? `<div class="msg-meta">${meta}</div>` : ''}
      <div class="bubble">${linkify(m.text)}</div>
      <div class="msg-actions ${m.status === 'failed' ? 'show' : ''}">${actions.join('')}</div>
    </div>`;
  }

  function fileMsgEl(m, g) {
    const t = m.t;
    const sp = live.speeds[t.id];
    const pct = t.size ? Math.min(100, (t.done / t.size) * 100) : 0;
    const count = t.count > 1 ? `${t.count} 个文件 · ` : '';
    let sub = '', bar = '';
    switch (t.status) {
      case 'waiting':
        sub = `${count}${fmtSize(t.size)} · ${t.dir === 'send' ? '等待对方接收…' : '准备中…'}`;
        bar = '<div class="bar wait"><i></i></div>';
        break;
      case 'running': {
        const rate = sp && sp.rate;
        const eta = rate ? fmtDur((t.size - t.done) / rate) : '';
        sub = `${fmtSize(t.done)} / ${fmtSize(t.size)}${rate ? ' · ' + fmtSize(rate) + '/s' : ''}${eta ? ' · 剩余 ' + eta : ''}`;
        bar = `<div class="bar"><i style="width:${pct.toFixed(1)}%"></i></div>`;
        break;
      }
      case 'done':
        sub = `${count}${fmtSize(t.size)} · <span class="ok">${t.dir === 'send' ? '已发送' : '已接收'}</span>`;
        break;
      case 'rejected':
        sub = `${count}${fmtSize(t.size)} · <span class="warn">对方拒绝了接收</span>`;
        break;
      case 'canceled':
        sub = `${count}${fmtSize(t.size)} · <span class="warn">${esc(t.error || '已取消')}</span>`;
        break;
      default:
        sub = `${count}${fmtSize(t.size)} · <span class="err">${esc(t.error || '失败')}</span>`;
    }
    const ops = [];
    if (t.status === 'waiting' || t.status === 'running') ops.push(`<button class="btn sm" data-act="cancel">取消</button>`);
    if (t.dir === 'recv' && t.status === 'done' && t.path) {
      const openable = t.count > 1 || SAFE_OPEN.test(t.path.replace(/[. ]+$/, ''));
      ops.push(`<button class="btn sm ${openable ? '' : 'primary'}" data-act="reveal">${isMac ? '在访达中显示' : '在文件夹中显示'}</button>`);
      if (openable) ops.push(`<button class="btn sm primary" data-act="open">打开</button>`);
    }
    if (t.dir === 'send' && ['error', 'canceled', 'rejected'].includes(t.status) && m.paths && m.paths.length) {
      ops.push(`<button class="btn sm" data-act="resend">重新发送</button>`);
    }
    return `<div class="msg ${m.dir} ${g ? 'grouped' : ''}" data-mid="${m.id}">
      ${g ? '' : `<div class="msg-meta">${hhmm(m.time)}</div>`}
      <div class="file-card">
        <div class="file-main">
          ${fileIcon(t.title, t.count)}
          <div class="file-info"><div class="file-name" title="${esc(t.title)}">${esc(t.title)}</div><div class="file-sub">${sub}</div></div>
        </div>
        ${bar}
        <div class="file-ops">${ops.join('')}</div>
      </div>
    </div>`;
  }

  $('messages').addEventListener('click', async (e) => {
    const a = e.target.closest('a[data-url]');
    if (a) { rt.BrowserOpenURL(a.dataset.url); return; }
    const b = e.target.closest('[data-act]');
    if (!b) return;
    const pid = live.selected;
    const m = findMsg(pid, b.closest('.msg').dataset.mid);
    if (!m) return;
    switch (b.dataset.act) {
      case 'copy': copy(m.text); break;
      case 'retry': deliverText(pid, m); break;
      case 'edit': $('text').value = m.text; autoGrow(); $('text').focus(); updateSendBtn(); break;
      case 'cancel': api.Cancel(m.t.id); break;
      case 'open': api.OpenFile(m.t.path).catch((err) => toast(errMsg(err), true)); break;
      case 'reveal': api.OpenPath(m.t.path); break;
      case 'resend': sendPaths(pid, m.paths); break;
    }
  });

  $('clear-chat').addEventListener('click', async () => {
    const pid = live.selected;
    if (!pid || !(store.chats[pid] || []).length) return;
    if (!(await api.Confirm('清空记录', `清空与「${peerInfo(pid).name}」的所有记录？已接收的文件不会被删除。`, '清空'))) return;
    // 进行中的传输保留，避免进度无处显示
    store.chats[pid] = store.chats[pid].filter((m) => m.type === 'file' && ['running', 'waiting'].includes(m.t.status));
    save();
    renderChat();
    renderPeers();
  });

  // ============ 发送 ============
  const drafts = {};
  const textEl = $('text');
  function autoGrow() {
    textEl.style.height = 'auto';
    textEl.style.height = Math.min(textEl.scrollHeight, 180) + 'px';
    textEl.style.overflowY = textEl.scrollHeight > 180 ? 'auto' : 'hidden';
  }
  function updateSendBtn() {
    $('send-text').disabled = !textEl.value.trim() || !isOnline(live.selected);
  }
  textEl.addEventListener('input', () => {
    if (live.selected) drafts[live.selected] = textEl.value;
    autoGrow();
    updateSendBtn();
  });
  textEl.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing && e.keyCode !== 229) {
      e.preventDefault();
      sendFromComposer();
    }
  });
  $('send-text').addEventListener('click', sendFromComposer);

  function sendFromComposer() {
    if (document.querySelector('.modal.show')) return;
    const pid = live.selected;
    const text = textEl.value;
    if (!text.trim() || !isOnline(pid)) return;
    textEl.value = '';
    drafts[pid] = '';
    autoGrow();
    updateSendBtn();
    deliverText(pid, addMsg(pid, { type: 'text', dir: 'out', text, status: 'sending' }));
  }

  async function deliverText(pid, m) {
    if (!isOnline(pid)) { toast('设备已离线', true); return; }
    m.status = 'sending';
    delete m.error;
    patchMsg(pid, m);
    try {
      await api.SendText(pid, m.text);
      m.status = 'sent';
    } catch (err) {
      m.status = 'failed';
      m.error = errMsg(err);
    }
    patchMsg(pid, m);
    save();
  }

  async function sendClipboard() {
    const pid = live.selected;
    if (!isOnline(pid)) return toast('请先选择一台在线设备', true);
    const text = await rt.ClipboardGetText();
    if (!text || !text.trim()) return toast('剪贴板里没有文本', true);
    deliverText(pid, addMsg(pid, { type: 'text', dir: 'out', text, status: 'sending' }));
  }
  $('send-clip').addEventListener('click', sendClipboard);

  async function sendPaths(pid, paths) {
    if (!paths || !paths.length) return;
    if (!isOnline(pid)) return toast('设备已离线', true);
    try {
      const tid = await api.SendPaths(pid, paths);
      const [, m] = findTransfer(tid);
      if (m) { m.paths = paths; patchMsg(pid, m); save(); } else live.pendingPaths[tid] = paths;
    } catch (err) {
      toast(errMsg(err), true);
    }
  }
  async function pick(fn) {
    const pid = live.selected;
    if (!isOnline(pid)) return toast('请先选择一台在线设备', true);
    const paths = await fn();
    sendPaths(pid, paths);
  }
  $('send-files').addEventListener('click', () => pick(api.PickFiles));
  $('send-folder').addEventListener('click', () => pick(api.PickFolder));

  // ============ 拖拽 ============
  // 页面层面只负责提示；文件路径由 Wails 的 OnFileDrop 给出。
  // 拖到左侧某台设备上 = 发给它；拖到其它地方 = 发给当前选中的设备。
  const overlay = $('drop-overlay');
  let dragDepth = 0, hoverPeer = null;
  function dropTargetAt(el) {
    const li = el && el.closest && el.closest('.peer');
    return li ? li.dataset.id : live.selected;
  }
  function updateDropHint(el) {
    const li = el && el.closest && el.closest('.peer');
    document.querySelectorAll('.peer.drop-target').forEach((x) => x !== li && x.classList.remove('drop-target'));
    if (li) li.classList.add('drop-target');
    hoverPeer = li ? li.dataset.id : null;
    const pid = dropTargetAt(el);
    const p = pid && peerInfo(pid);
    $('drop-text').textContent = !pid ? '拖到左侧的设备上发送' : isOnline(pid) ? `松开发送给 ${p.name}` : `${p.name} 当前离线`;
    overlay.classList.toggle('show', !li);
  }
  function endDrag() {
    dragDepth = 0;
    hoverPeer = null;
    overlay.classList.remove('show');
    document.querySelectorAll('.peer.drop-target').forEach((x) => x.classList.remove('drop-target'));
  }
  const hasFiles = (e) => e.dataTransfer && [...e.dataTransfer.types].includes('Files');
  window.addEventListener('dragenter', (e) => { if (!hasFiles(e)) return; e.preventDefault(); dragDepth++; updateDropHint(e.target); });
  window.addEventListener('dragover', (e) => { if (!hasFiles(e)) return; e.preventDefault(); updateDropHint(e.target); });
  window.addEventListener('dragleave', (e) => { if (!hasFiles(e)) return; if (--dragDepth <= 0) endDrag(); });
  window.addEventListener('drop', (e) => { if (hasFiles(e)) e.preventDefault(); setTimeout(endDrag, 0); });

  function onFileDrop(x, y, paths) {
    const el = document.elementFromPoint(x, y);
    const pid = hoverPeer || dropTargetAt(el);
    endDrag();
    if (!paths || !paths.length) return;
    if (!pid) return toast('请把文件拖到左侧的设备上', true);
    if (!isOnline(pid)) return toast(`${peerInfo(pid).name} 当前离线`, true);
    if (pid !== live.selected) select(pid);
    sendPaths(pid, paths);
  }

  // ============ 设置 ============
  function openModal(id) { $(id).classList.add('show'); }
  function closeModal(id) { $(id).classList.remove('show'); }
  function openSettings() {
    const c = live.me.config;
    $('cfg-name').value = c.name;
    $('cfg-dir').value = c.saveDir;
    $('cfg-autocopy').checked = c.autoCopy;
    $('cfg-confirm').checked = c.confirmFiles;
    $('cfg-notify').checked = c.notify;
    openModal('settings');
    setTimeout(() => $('cfg-name').focus(), 50);
  }
  $('settings-btn').addEventListener('click', openSettings);
  document.querySelectorAll('[data-close]').forEach((b) => b.addEventListener('click', () => closeModal(b.closest('.modal').id)));
  $('settings').addEventListener('mousedown', (e) => { if (e.target.id === 'settings') closeModal('settings'); });
  $('cfg-dir-btn').addEventListener('click', async () => {
    const d = await api.ChooseSaveDir();
    if (d) $('cfg-dir').value = d;
  });
  $('cfg-dir-open').addEventListener('click', () => api.OpenSaveDir());
  $('cfg-name').addEventListener('keydown', (e) => { if (e.key === 'Enter') $('cfg-save').click(); });
  $('cfg-save').addEventListener('click', async () => {
    if (!$('cfg-name').value.trim()) return toast('名称不能为空', true);
    live.me.config = await api.SetConfig({
      ...live.me.config,
      name: $('cfg-name').value.trim(),
      saveDir: $('cfg-dir').value,
      autoCopy: $('cfg-autocopy').checked,
      confirmFiles: $('cfg-confirm').checked,
      notify: $('cfg-notify').checked,
    });
    renderMe();
    closeModal('settings');
    toast('设置已保存');
  });

  // ============ 接收确认 ============
  let offerTimer;
  function showNextOffer() {
    clearInterval(offerTimer);
    const o = live.offers[0];
    if (!o) { closeModal('offer'); return; }
    const p = o.fromId ? peerInfo(o.fromId) : { id: o.from, name: o.from };
    setAvatar($('offer-avatar'), { ...p, name: o.from || p.name });
    $('offer-from').textContent = `${o.from} 想发送文件给你`;
    $('offer-sub').textContent = `${o.count} 个文件 · 共 ${fmtSize(o.size)}`;
    const names = o.names || [];
    $('offer-list').innerHTML = names.map((n) => `<li>${fileIcon(n, 1)}<span class="n" title="${esc(n)}">${esc(n)}</span></li>`).join('') +
      (o.count > names.length ? `<li class="more">… 还有 ${o.count - names.length} 个文件</li>` : '');
    const deadline = o.received + 60000;
    const tick = () => {
      const left = Math.max(0, Math.round((deadline - Date.now()) / 1000));
      $('offer-yes').textContent = `接收 (${left})`;
    };
    tick();
    offerTimer = setInterval(tick, 1000);
    openModal('offer');
  }
  function answerOffer(ok) {
    const o = live.offers.shift();
    if (o) api.RespondOffer(o.reqId, ok);
    showNextOffer();
  }
  $('offer-yes').addEventListener('click', () => answerOffer(true));
  $('offer-no').addEventListener('click', () => answerOffer(false));

  // ============ 快捷键 ============
  document.addEventListener('keydown', (e) => {
    const mod = isMac ? e.metaKey : e.ctrlKey;
    if (e.key === 'Escape') {
      if ($('settings').classList.contains('show')) closeModal('settings');
      else if (!$('add-form').hidden) $('add-form').hidden = true;
      return;
    }
    // 弹窗打开时不响应其它快捷键；接收确认必须点按钮，避免打字时的回车误接收
    if (document.querySelector('.modal.show')) return;
    if (mod && e.key === ',') { e.preventDefault(); openSettings(); }
    else if (mod && e.key.toLowerCase() === 'o') { e.preventDefault(); pick(api.PickFiles); }
    else if (mod && e.shiftKey && e.key.toLowerCase() === 'v') { e.preventDefault(); sendClipboard(); }
  });
  window.addEventListener('focus', () => {
    const pid = live.selected;
    if (pid && store.unread[pid]) { delete store.unread[pid]; save(); renderPeers(); }
  });

  // ============ 通知 ============
  function notify(title, body) {
    if (document.hasFocus() || !live.me.config.notify) return;
    api.Notify(title, body).catch(() => {});
  }

  // ============ 后端事件 ============
  function rememberPeer(p) {
    const old = store.peers[p.id];
    if (!old || old.name !== p.name || old.ip !== p.ip || old.os !== p.os || old.port !== p.port) {
      store.peers[p.id] = { id: p.id, name: p.name, os: p.os, ip: p.ip, port: p.port };
      save();
    }
  }

  // 先是对方主动联系（learned:ID），后来又通过广播 / 手动添加在同一地址认识了它：把会话合并过去
  function mergeLearned(p) {
    const lk = 'learned:' + p.id;
    const lp = store.peers[lk];
    if (!lp || lp.ip !== p.ip || !store.chats[lk]) return;
    store.chats[p.id] = [...(store.chats[p.id] || []), ...store.chats[lk]].sort((a, b) => a.time - b.time).slice(-MAX_MSGS);
    store.unread[p.id] = (store.unread[p.id] || 0) + (store.unread[lk] || 0);
    delete store.chats[lk];
    delete store.unread[lk];
    delete store.peers[lk];
    if (live.selected === lk) live.selected = p.id;
    save();
  }

  function onPeers(list) {
    live.online = new Map((list || []).map((p) => [p.id, p]));
    for (const p of live.online.values()) { rememberPeer(p); if (!p.id.startsWith('learned:')) mergeLearned(p); }
    // 只有一台设备且还没选时，自动选中它
    if (!live.selected && live.online.size === 1) select([...live.online.keys()][0]);
    else { renderPeers(); if (live.selected) renderChatHead(); else renderChat(); }
  }

  // 没有可信 ID（对方身份未核实）时单独归到一个会话，不按名称并入已知设备，防止冒充
  const peerKey = (id, name) => id || 'unverified:' + name;
  function ensurePeer(pid, name) {
    if (!store.peers[pid]) store.peers[pid] = { id: pid, name: name || '未知设备' };
  }

  function onText(m) {
    const pid = peerKey(m.fromId, m.from);
    ensurePeer(pid, m.from);
    addMsg(pid, { type: 'text', dir: 'in', text: m.text, copied: m.copied, time: m.time });
    if (pid !== live.selected || !document.hasFocus()) {
      toast(m.copied ? `收到 ${m.from} 的文本，已复制到剪贴板` : `收到 ${m.from} 的文本`);
    }
    notify(m.from, (m.copied ? '已复制到剪贴板：' : '') + m.text.slice(0, 120));
  }

  function onTransfer(t) {
    const now = performance.now();
    const sp = live.speeds[t.id];
    if (!sp) live.speeds[t.id] = { at: now, done: t.done, rate: 0 };
    else if (now - sp.at > 500) {
      const inst = ((t.done - sp.done) / (now - sp.at)) * 1000;
      sp.rate = sp.rate ? sp.rate * 0.6 + inst * 0.4 : inst; // 平滑一下，避免速度跳动
      sp.at = now;
      sp.done = t.done;
    }

    let [pid, m] = findTransfer(t.id);
    const prevStatus = m && m.t.status;
    if (!m) {
      pid = peerKey(t.peerId, t.peer);
      ensurePeer(pid, t.peer);
      m = addMsg(pid, { type: 'file', dir: t.dir === 'send' ? 'out' : 'in', t, time: t.time, paths: live.pendingPaths[t.id] });
      delete live.pendingPaths[t.id];
    } else {
      m.t = t;
      patchMsg(pid, m);
    }
    const finished = !['running', 'waiting'].includes(t.status);
    if (finished && prevStatus !== t.status) {
      delete live.speeds[t.id];
      save();
      renderPeers();
      if (t.dir === 'recv' && t.status === 'done') {
        if (pid !== live.selected || !document.hasFocus()) toast(`已收到 ${t.title}`);
        notify(`收到 ${t.peer} 的文件`, t.title + ' · ' + fmtSize(t.size));
      }
      if (t.dir === 'send' && t.status === 'rejected') toast(`${t.peer} 拒绝了接收`, true);
    }
  }

  function onOffer(o) {
    o.received = Date.now();
    live.offers.push(o);
    if (live.offers.length === 1) showNextOffer();
    // 不主动抢焦点（用户可能正在别的应用里打字），用系统通知提醒
    notify(`${o.from} 想发送文件给你`, `${o.title} · ${fmtSize(o.size)}`);
  }
  function onOfferClosed(id) {
    const first = live.offers[0] && live.offers[0].reqId === id;
    live.offers = live.offers.filter((o) => o.reqId !== id);
    if (first) showNextOffer();
  }

  // ============ 启动 ============
  async function init() {
    api = window.go.main.App;
    rt = window.runtime;
    if (isMac) document.body.classList.add('mac');
    $('send-files').title = `发送文件 (${MOD} + O)`;
    $('send-clip').title = `发送剪贴板 (${MOD} + Shift + V)`;
    $('settings-btn').title = `设置 (${MOD} + ,)`;

    const [state, hist] = await Promise.all([api.GetState(), api.LoadHistory()]);
    live.me = state;
    loadStore(hist);
    renderMe();
    if (state.error) toast(state.error, true);

    rt.EventsOn('peers', onPeers);
    rt.EventsOn('text', onText);
    rt.EventsOn('transfer', onTransfer);
    rt.EventsOn('offer', onOffer);
    rt.EventsOn('offer-closed', onOfferClosed);
    rt.OnFileDrop(onFileDrop, false);

    onPeers(state.peers);
    if (!live.selected) renderChat();
  }

  (function wait() {
    if (window.go && window.go.main && window.runtime) init();
    else setTimeout(wait, 20);
  })();
})();

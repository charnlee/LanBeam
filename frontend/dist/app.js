(() => {
  const $ = (id) => document.getElementById(id);
  const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  const OS_ICON = { darwin: '💻', windows: '🖥️', linux: '🐧' };
  const osIcon = (os) => OS_ICON[os] || '💻';

  const state = { me: null, peers: [], selected: null, feed: [], speeds: {}, offerQueue: [] };
  let api, rt;

  // ---------- 工具 ----------
  function fmtSize(n) {
    if (n < 1024) return n + ' B';
    const u = ['KB', 'MB', 'GB', 'TB'];
    let i = -1;
    do { n /= 1024; i++; } while (n >= 1024 && i < u.length - 1);
    return n.toFixed(n < 10 ? 1 : 0) + ' ' + u[i];
  }
  const fmtTime = (t) => new Date(t).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' });
  let toastTimer;
  function toast(msg, isErr) {
    const t = $('toast');
    t.textContent = msg;
    t.className = 'toast show' + (isErr ? ' err' : '');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => (t.className = 'toast'), 2400);
  }
  const errMsg = (e) => (typeof e === 'string' ? e : (e && e.message) || '操作失败');

  // ---------- 设备 ----------
  function renderMe() {
    const s = state.me;
    $('me-name').textContent = s.config.name || '本机';
    $('me-ip').textContent = (s.ips.length ? s.ips.join('  ') : '未连接网络') + (s.port && s.port !== 45678 ? ` · 端口 ${s.port}` : '');
    if (s.error) toast(s.error, true);
  }

  function renderPeers() {
    const ul = $('peers');
    $('peer-count').textContent = state.peers.length;
    $('peers-empty').style.display = state.peers.length ? 'none' : '';
    if (state.selected && !state.peers.find((p) => p.id === state.selected)) state.selected = null;
    if (!state.selected && state.peers.length === 1) state.selected = state.peers[0].id;
    ul.innerHTML = state.peers.map((p) => `
      <li class="peer ${p.id === state.selected ? 'active' : ''}" data-id="${esc(p.id)}">
        <div class="peer-icon">${osIcon(p.os)}</div>
        <div class="peer-info">
          <div class="peer-name">${esc(p.name)}</div>
          <div class="peer-ip">${esc(p.ip)}${p.manual ? ' · 手动' : ''}</div>
        </div>
        ${p.manual ? `<button class="peer-del" title="移除" data-del="${esc(p.id)}">✕</button>` : ''}
      </li>`).join('');
    renderTarget();
  }

  function renderTarget() {
    const p = state.peers.find((x) => x.id === state.selected);
    $('compose').classList.toggle('disabled', !p);
    $('target').innerHTML = p
      ? `<div class="peer-icon">${osIcon(p.os)}</div><div><div class="target-name">发送到 ${esc(p.name)}</div><div class="target-ip">${esc(p.ip)}:${p.port}</div></div>`
      : `<div class="target-empty">${state.peers.length ? '← 选择一台设备' : '等待发现设备…（双方需在同一局域网，或手动添加对方 IP）'}</div>`;
  }

  $('peers').addEventListener('click', (e) => {
    const del = e.target.closest('[data-del]');
    if (del) { api.RemovePeer(del.dataset.del); return; }
    const li = e.target.closest('.peer');
    if (li) { state.selected = li.dataset.id; renderPeers(); $('text').focus(); }
  });

  $('add-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const v = $('add-ip').value.trim();
    if (!v) return;
    try {
      const p = await api.AddPeer(v);
      state.selected = p.id;
      $('add-ip').value = '';
      toast('已添加 ' + p.name);
    } catch (err) { toast(errMsg(err), true); }
  });

  // ---------- 记录 ----------
  function pushFeed(item) {
    state.feed.unshift(item);
    if (state.feed.length > 300) state.feed.length = 300;
    renderFeed();
  }

  function transferHTML(t) {
    const sp = state.speeds[t.id];
    const pct = t.size ? Math.min(100, (t.done / t.size) * 100) : (t.status === 'done' ? 100 : 0);
    let meta = '';
    const count = t.count > 1 ? `${t.count} 个文件 · ` : '';
    switch (t.status) {
      case 'waiting': meta = `${count}${fmtSize(t.size)} · 等待对方确认…`; break;
      case 'running': meta = `${count}${fmtSize(t.done)} / ${fmtSize(t.size)}${sp && sp.rate ? ' · ' + fmtSize(sp.rate) + '/s' : ''}`; break;
      case 'done': meta = `${count}${fmtSize(t.size)} · <span class="ok">${t.dir === 'send' ? '已发送' : '已接收'}</span>`; break;
      default: meta = `${count}${fmtSize(t.size)} · <span class="err">${esc(t.error || '失败')}</span>`;
    }
    const ops = [];
    if (t.status === 'waiting' || (t.status === 'running' && t.dir === 'send')) ops.push(`<button class="btn small" data-cancel="${t.id}">取消</button>`);
    if (t.dir === 'recv' && t.status === 'done' && t.path) ops.push(`<button class="btn small" data-open="${esc(t.path)}">打开位置</button>`);
    return `
      <div class="item-icon">${t.dir === 'send' ? '↑' : '↓'}</div>
      <div class="item-body">
        <div class="item-head"><b>${t.dir === 'send' ? '发给 ' : '来自 '}${esc(t.peer)}</b><span>文件</span><span class="item-time">${fmtTime(t.time)}</span></div>
        <div class="item-title">${esc(t.title)}</div>
        <div class="item-meta">${meta}</div>
        ${t.status === 'running' || t.status === 'waiting' ? `<div class="bar"><i style="width:${pct}%"></i></div>` : ''}
      </div>
      ${ops.length ? `<div class="item-ops">${ops.join('')}</div>` : ''}`;
  }

  function textHTML(m, i) {
    return `
      <div class="item-icon">${m.dir === 'send' ? '↑' : '↓'}</div>
      <div class="item-body">
        <div class="item-head"><b>${m.dir === 'send' ? '发给 ' : '来自 '}${esc(m.peer)}</b><span>文本</span><span class="item-time">${fmtTime(m.time)}</span></div>
        <div class="item-text">${esc(m.text)}</div>
      </div>
      <div class="item-ops"><button class="btn small" data-copy="${i}">复制</button></div>`;
  }

  function renderFeed() {
    $('feed-empty').style.display = state.feed.length ? 'none' : '';
    $('feed').innerHTML = state.feed.map((it, i) =>
      `<li class="item ${it.dir}" data-tid="${it.kind === 'file' ? it.t.id : ''}">${it.kind === 'file' ? transferHTML(it.t) : textHTML(it, i)}</li>`
    ).join('');
  }

  function updateTransfer(t) {
    const prev = state.speeds[t.id];
    const now = performance.now();
    if (!prev) state.speeds[t.id] = { at: now, done: t.done, rate: 0 };
    else if (now - prev.at > 400) {
      prev.rate = ((t.done - prev.done) / (now - prev.at)) * 1000;
      prev.at = now; prev.done = t.done;
    }
    const item = state.feed.find((x) => x.kind === 'file' && x.t.id === t.id);
    if (!item) { pushFeed({ kind: 'file', dir: t.dir, t }); return; }
    item.t = t;
    const li = document.querySelector(`[data-tid="${t.id}"]`);
    if (li) li.innerHTML = transferHTML(t); else renderFeed();
    if (t.status === 'done' && t.dir === 'recv') toast(`已收到 ${t.title}`);
    if (t.status === 'rejected') toast('对方拒绝了接收', true);
  }

  $('feed').addEventListener('click', async (e) => {
    const b = e.target.closest('button');
    if (!b) return;
    if (b.dataset.copy !== undefined) {
      await rt.ClipboardSetText(state.feed[+b.dataset.copy].text);
      toast('已复制');
    } else if (b.dataset.cancel) api.Cancel(b.dataset.cancel);
    else if (b.dataset.open) api.OpenPath(b.dataset.open);
  });
  $('clear-feed').addEventListener('click', () => {
    state.feed = state.feed.filter((x) => x.kind === 'file' && (x.t.status === 'running' || x.t.status === 'waiting'));
    renderFeed();
  });

  // ---------- 发送 ----------
  const target = () => state.peers.find((p) => p.id === state.selected);

  async function sendText(text) {
    const p = target();
    if (!p) return toast('请先选择设备', true);
    if (!text) return toast('没有可发送的文本', true);
    try {
      await api.SendText(p.id, text);
      pushFeed({ kind: 'text', dir: 'send', peer: p.name, text, time: Date.now() });
      return true;
    } catch (err) { toast(errMsg(err), true); }
  }

  $('send-text').addEventListener('click', async () => {
    if (await sendText($('text').value)) $('text').value = '';
  });
  $('text').addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) { e.preventDefault(); $('send-text').click(); }
  });
  $('send-clip').addEventListener('click', async () => {
    const text = await rt.ClipboardGetText();
    sendText(text);
  });

  async function guard(fn) {
    const p = target();
    if (!p) return toast('请先选择设备', true);
    try { await fn(p.id); } catch (err) { toast(errMsg(err), true); }
  }
  $('send-files').addEventListener('click', () => guard((id) => api.PickFiles(id)));
  $('send-folder').addEventListener('click', () => guard((id) => api.PickFolder(id)));

  // 拖拽：HTML 层只负责显示提示，真正的路径由 Wails 的 OnFileDrop 提供
  let dragDepth = 0;
  const overlay = $('drop-overlay');
  window.addEventListener('dragenter', (e) => {
    e.preventDefault();
    dragDepth++;
    const p = target();
    $('drop-text').textContent = p ? `松开发送给 ${p.name}` : '请先选择一台设备';
    overlay.classList.add('show');
  });
  window.addEventListener('dragover', (e) => e.preventDefault());
  window.addEventListener('dragleave', () => { if (--dragDepth <= 0) { dragDepth = 0; overlay.classList.remove('show'); } });
  window.addEventListener('drop', (e) => { e.preventDefault(); dragDepth = 0; overlay.classList.remove('show'); });

  // ---------- 设置 ----------
  function openSettings() {
    const c = state.me.config;
    $('cfg-name').value = c.name;
    $('cfg-dir').value = c.saveDir;
    $('cfg-autocopy').checked = c.autoCopy;
    $('cfg-confirm').checked = c.confirmFiles;
    $('settings').classList.add('show');
  }
  $('settings-btn').addEventListener('click', openSettings);
  $('cfg-cancel').addEventListener('click', () => $('settings').classList.remove('show'));
  $('cfg-dir-btn').addEventListener('click', async () => {
    const d = await api.ChooseSaveDir();
    if (d) $('cfg-dir').value = d;
  });
  $('cfg-save').addEventListener('click', async () => {
    state.me.config = await api.SetConfig({
      id: state.me.config.id,
      name: $('cfg-name').value,
      saveDir: $('cfg-dir').value,
      autoCopy: $('cfg-autocopy').checked,
      confirmFiles: $('cfg-confirm').checked,
    });
    renderMe();
    $('settings').classList.remove('show');
    toast('已保存');
  });

  // ---------- 接收确认 ----------
  function showNextOffer() {
    const o = state.offerQueue[0];
    if (!o) { $('offer').classList.remove('show'); return; }
    $('offer-title').textContent = `${o.from} 想发送文件给你`;
    const more = o.count > o.names.length ? `<li>… 共 ${o.count} 个文件</li>` : '';
    $('offer-body').innerHTML = `<div><b>${esc(o.title)}</b> · ${fmtSize(o.size)}</div><ul>${o.names.map((n) => `<li>${esc(n)}</li>`).join('')}${more}</ul>`;
    $('offer').classList.add('show');
  }
  function answerOffer(ok) {
    const o = state.offerQueue.shift();
    if (o) api.RespondOffer(o.reqId, ok);
    showNextOffer();
  }
  $('offer-yes').addEventListener('click', () => answerOffer(true));
  $('offer-no').addEventListener('click', () => answerOffer(false));

  // ---------- 启动 ----------
  async function init() {
    api = window.go.main.App;
    rt = window.runtime;
    state.me = await api.GetState();
    state.peers = state.me.peers || [];
    renderMe();
    renderPeers();
    renderFeed();

    rt.EventsOn('peers', (list) => { state.peers = list || []; renderPeers(); });
    rt.EventsOn('transfer', updateTransfer);
    rt.EventsOn('text', (m) => {
      pushFeed({ kind: 'text', dir: 'recv', peer: m.from, text: m.text, time: m.time });
      toast(state.me.config.autoCopy ? `收到 ${m.from} 的文本，已复制到剪贴板` : `收到 ${m.from} 的文本`);
    });
    rt.EventsOn('offer', (o) => { state.offerQueue.push(o); if (state.offerQueue.length === 1) showNextOffer(); });
    rt.EventsOn('offer-closed', (id) => {
      const wasFirst = state.offerQueue[0] && state.offerQueue[0].reqId === id;
      state.offerQueue = state.offerQueue.filter((o) => o.reqId !== id);
      if (wasFirst) showNextOffer();
    });
    rt.OnFileDrop((x, y, paths) => {
      overlay.classList.remove('show');
      dragDepth = 0;
      if (paths && paths.length) guard((id) => api.SendPaths(id, paths));
    }, false);
  }

  (function wait() {
    if (window.go && window.go.main && window.runtime) init();
    else setTimeout(wait, 30);
  })();
})();

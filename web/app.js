/* startAllSs-admin 前端逻辑 —— 纯原生，无构建 */
const TOKEN = new URLSearchParams(location.search).get('token') || '';

async function api(path, opts = {}) {
  const h = { 'Content-Type': 'application/json', ...(opts.headers || {}) };
  if (TOKEN) h['X-Admin-Token'] = TOKEN;
  const r = await fetch(path, { ...opts, headers: h });
  const t = await r.text();
  let j;
  try { j = t ? JSON.parse(t) : {}; } catch (e) { j = { raw: t }; }
  if (!r.ok) throw new Error(j.error || t || ('HTTP ' + r.status));
  return j;
}

let cfg = null;
let selIdx = 0;
let autoTimer = null;
let svcStates = {};          // key -> 运行状态（后端 /api/services/status）
let svcStatusBusy = false;
let svcTimer = null;

function esc(s) {
  return String(s == null ? '' : s).replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));
}

/* 本地访问地址：scheme://host:port/（不带探活路径，方便直接打开首页） */
function localBase(s) {
  if (!s || !s.localPort) return '';
  const scheme = s.localScheme || 'http';
  const host = s.localHost || '127.0.0.1';
  return `${scheme}://${host}:${s.localPort}/`;
}

function toast(msg, kind = '') {
  const el = document.getElementById('toast');
  el.textContent = msg;
  el.className = 'toast ' + kind;
  el.style.display = 'block';
  clearTimeout(el._t);
  el._t = setTimeout(() => (el.style.display = 'none'), 2600);
}

/* ---------- Tabs ---------- */
document.querySelectorAll('.tab').forEach(t => {
  t.onclick = () => {
    document.querySelectorAll('.tab').forEach(x => x.classList.remove('active'));
    t.classList.add('active');
    ['svc', 'global', 'run', 'logs', 'ld'].forEach(k => {
      document.getElementById('tab-' + k).style.display = (k === t.dataset.tab) ? '' : 'none';
    });
    if (t.dataset.tab === 'logs') refreshLogs();
    if (t.dataset.tab === 'ld') refreshLaunchd();
    if (t.dataset.tab === 'svc') refreshSvcStatus();
  };
});

/* ---------- Config load ---------- */
async function loadCfg() {
  cfg = await api('/api/config');
  renderSvcList();
  if (cfg.services[selIdx]) renderEditor();
  renderGlobal();
  refreshLaunchd();
  refreshSvcStatus();
}

/* ---------- 单服务运行状态 ---------- */
function stateDot(st) {
  if (!st || !st.enabled) return '';
  const h = st.health || {};
  if (st.state === 'running') return (h.url && !h.ok) ? 'warn' : 'ok';
  if (st.state === 'partial') return 'warn';
  if (st.state === 'stopped') return '';
  return 'err';
}

function paintStatus(key) {
  const el = document.querySelector('.svc-card .stat[data-st="' + key + '"]');
  if (!el) return;
  const st = svcStates[key];
  if (!st) {
    el.innerHTML = '<span class="dot"></span><span class="txt">检查中…</span>';
    return;
  }
  const h = st.health || {};
  const bits = [
    `<span class="dot ${stateDot(st)}"></span>`,
    `<span class="txt">${esc(st.label || st.state || '未知')}</span>`,
  ];
  if (st.type === 'tmux' || st.type === 'process') {
    bits.push(`<span class="meta">tmux ${esc(st.tmuxSession || '-')}${st.tmuxRunning ? '' : '（缺失）'}${st.pid ? ' · PID ' + st.pid : ''}</span>`);
  } else if (st.containers && st.containers.length) {
    const run = st.containers.filter(c => c.state === 'running').length;
    bits.push(`<span class="meta">容器 ${run}/${st.containers.length}</span>`);
  }
  if (h.url) {
    bits.push(h.ok
      ? `<span class="meta">探活 ${h.code}${h.elapsed ? ' · ' + esc(h.elapsed) : ''}</span>`
      : `<span class="meta warn-txt">探活失败${h.code ? ' ' + h.code : ''}</span>`);
  }
  if (st.watchdogLabel) {
    bits.push(`<span class="meta ${st.watchdogLoaded ? '' : 'warn-txt'}">守护 ${st.watchdogLoaded ? '运行中' : '已暂停'}</span>`);
  }
  if (st.stopped) {
    bits.push('<span class="meta warn-txt">手工停止 · 自愈与探活已跳过</span>');
  }
  el.innerHTML = bits.join('');
  el.title = [
    st.message || '',
    h.url ? '探活地址: ' + h.url : '',
    h.error || '',
  ].filter(Boolean).join('\n');
}

function paintAllStatus() {
  Object.keys(svcStates).forEach(paintStatus);
  paintEditorStatus();
}

function paintEditorStatus() {
  const el = document.getElementById('ed-status');
  if (!el) return;
  const s = cfg && cfg.services[selIdx];
  if (!s) return;
  const st = svcStates[s.key];
  if (!st) { el.innerHTML = '状态检查中…'; return; }
  const h = st.health || {};
  const bits = [`<span class="dot ${stateDot(st)}"></span>`, `<b>${esc(st.label || st.state)}</b>`];
  if (st.type === 'tmux' || st.type === 'process') {
    bits.push(`<span>tmux 会话 ${esc(st.tmuxSession || '-')} ${st.tmuxRunning ? '存在' : '缺失'}${st.pid ? ' · PID ' + st.pid : ''}</span>`);
  } else {
    (st.containers || []).forEach(c => {
      bits.push(`<span class="cchip">${c.exists ? (c.state === 'running' ? '●' : '○') : '⊘'} ${esc(c.name)}${c.health ? ' · ' + esc(c.health) : ''}</span>`);
    });
  }
  if (h.url) {
    bits.push(`<span>探活 ${h.ok ? '正常' : '失败'}${h.code ? ' · HTTP ' + h.code : ''}${h.error ? ' · ' + esc(h.error) : ''}</span>`);
  }
  if (st.watchdogLabel) {
    bits.push(`<span>自愈守护 ${esc(st.watchdogLabel)} ${st.watchdogLoaded ? '运行中' : '已暂停'}</span>`);
  }
  if (st.stopped) bits.push('<span>手工停止 · 自愈与探活已跳过（点「启动」恢复）</span>');
  if (st.message) bits.push(`<span class="muted">${esc(st.message)}</span>`);
  bits.push(`<span class="muted">检查于 ${esc(st.checkedAt || '')}</span>`);
  el.innerHTML = bits.join('');
}

async function refreshSvcStatus(manual = false) {
  if (svcStatusBusy) return;
  svcStatusBusy = true;
  try {
    const r = await api('/api/services/status');
    svcStates = {};
    (r.services || []).forEach(st => { svcStates[st.key] = st; });
    paintAllStatus();
  } catch (e) {
    if (manual) toast('状态刷新失败: ' + e.message, 'err');
  } finally {
    svcStatusBusy = false;
  }
}

function showSvcOutput(key, text) {
  document.getElementById('svc-runlog').style.display = '';
  document.getElementById('svc-runlog-key').textContent = key;
  document.getElementById('svc-out').textContent = text;
}

const ACT_LABEL = { start: '启动', stop: '停止', restart: '重启' };

async function doSvcAction(key, action, btn) {
  const label = ACT_LABEL[action] || action;
  if (action === 'stop' && !confirm(`确认停止服务「${key}」？\n该操作只停容器/tmux 会话，不会删除容器。`)) return;
  let old = '';
  if (btn) { old = btn.textContent; btn.disabled = true; btn.textContent = '…'; }
  try {
    const r = await api('/api/services/action', { method: 'POST', body: JSON.stringify({ key, action }) });
    if (r.status) svcStates[key] = r.status;
    paintAllStatus();
    showSvcOutput(key, `$ ${label} ${key}\n\n` + (r.output || '(无输出)') + (r.error ? `\n[错误] ${r.error}` : ''));
    toast(`${key} ${label}${r.ok ? '完成' : '失败'}${r.error ? '：' + r.error : ''}`, r.ok ? 'ok' : 'err');
    refreshSvcStatus();
  } catch (e) {
    toast(`${label} ${key} 失败: ${e.message}`, 'err');
  } finally {
    if (btn) { btn.disabled = false; btn.textContent = old; }
  }
}

document.getElementById('btn-svc-refresh').onclick = () => refreshSvcStatus(true);
document.getElementById('svc-auto').onchange = updateSvcAutoTimer;
document.getElementById('svc-runlog-close').onclick = () => {
  document.getElementById('svc-runlog').style.display = 'none';
};

function updateSvcAutoTimer() {
  const on = document.getElementById('svc-auto') && document.getElementById('svc-auto').checked;
  if (svcTimer) { clearInterval(svcTimer); svcTimer = null; }
  if (on) {
    svcTimer = setInterval(() => {
      if (document.getElementById('tab-svc').style.display === 'none') return;
      refreshSvcStatus();
    }, 15000);
  }
}
updateSvcAutoTimer();

/* ---------- Service list ---------- */
function renderSvcList() {
  const box = document.getElementById('svc-list');
  box.innerHTML = '';
  cfg.services.forEach((s, i) => {
    const card = document.createElement('div');
    card.className = 'svc-card' + (i === selIdx ? ' active' : '');
    const pub = (s.publics || []).map(p => p.subdomain).filter(Boolean).join(',');
    card.innerHTML = `
      <div class="k">${s.key} <span class="tag">${s.type}</span>${s.builtin ? '' : ' <span class="tag">本地</span>'}</div>
      <div class="n">${esc(s.name || '(未命名)')}</div>
      <div class="stat" data-st="${s.key}"><span class="dot"></span><span class="txt">检查中…</span></div>
      <div class="meta">📁 ${esc(s.dir || '-')}</div>
      <div class="meta">${s.type === 'process'
        ? '⚙ ' + esc(s.command || '-')
        : '🐳 ' + esc((s.containers || []).join(', ') || '-') + '　→　' + esc(pub || '仅本地（无域名映射）')}</div>
      <div class="meta">${localBase(s)
        ? `<a class="svc-link" href="${esc(localBase(s))}" target="_blank" rel="noopener"
             title="新窗口打开 ${esc(localBase(s))}">🔌 ${esc(localBase(s))} ↗</a>`
        : '🔌 未配置本地端口'}</div>
      <div class="acts">
        <button data-svcact="start" data-key="${s.key}" title="启动该服务">▶ 启动</button>
        <button data-svcact="restart" data-key="${s.key}" title="重启该服务">↻ 重启</button>
        <button class="danger" data-svcact="stop" data-key="${s.key}" title="停止该服务">■ 停止</button>
      </div>`;
    card.onclick = () => { selIdx = i; renderSvcList(); renderEditor(); };
    card.querySelectorAll('[data-svcact]').forEach(b => {
      b.onclick = (ev) => { ev.stopPropagation(); doSvcAction(b.dataset.key, b.dataset.svcact, b); };
    });
    card.querySelectorAll('a').forEach(a => {
      a.onclick = (ev) => ev.stopPropagation();  // 只打开链接，不顺带选中卡片
    });
    box.appendChild(card);
  });
  paintAllStatus();
}

/* ---------- Service editor ---------- */
function renderEditor() {
  const s = cfg.services[selIdx];
  if (!s) return;
  document.getElementById('svc-editor').style.display = '';
  document.getElementById('ed-key').textContent = s.key;
  document.getElementById('ed-name').value = s.name || '';
  document.getElementById('ed-type').value = s.type || 'docker-single';
  document.getElementById('ed-dir').value = s.dir || '';
  document.getElementById('ed-containers').value = (s.containers || []).join(', ');
  document.getElementById('ed-command').value = s.command || '';
  document.getElementById('ed-tmux').value = s.tmuxSession || '';
  document.getElementById('ed-logfile').value = s.logFile || '';
  document.getElementById('ed-watchdog').value = s.watchdogLabel || '';
  document.getElementById('ed-scheme').value = s.localScheme || 'http';
  document.getElementById('ed-host').value = s.localHost || '127.0.0.1';
  document.getElementById('ed-port').value = s.localPort || '';
  document.getElementById('ed-lpath').value = s.localHealthPath || '/';
  const open = document.getElementById('ed-open');
  if (open) {
    if (s.localPort > 0) {
      open.href = localBase(s);
      open.textContent = '↗ 打开本地服务（' + localBase(s) + '）';
      open.style.display = '';
    } else {
      open.removeAttribute('href');
      open.style.display = 'none';
    }
  }
  if (!s.publics) s.publics = [];   // 空 = 无域名映射，仅本地托管（不自动补子域名）
  renderPublics();
  renderExtras();
  document.getElementById('ed-preview').style.display = 'none';
  paintEditorStatus();
}

function renderPublics() {
  const s = cfg.services[selIdx];
  const box = document.getElementById('ed-publics');
  box.innerHTML = '';
  s.publics.forEach((p, i) => {
    const row = document.createElement('div');
    row.className = 'subrow';
    row.innerHTML = `
      <input placeholder="子域名，如 chat" value="${p.subdomain || ''}" data-i="${i}" data-f="subdomain" style="flex:1">
      <input placeholder="探活路径，如 /" value="${p.healthPath || '/'}" data-i="${i}" data-f="healthPath" style="flex:1">
      <button class="icon-btn" data-del="${i}" title="删除">🗑</button>`;
    box.appendChild(row);
  });
  box.querySelectorAll('input').forEach(inp => {
    inp.oninput = () => {
      const i = +inp.dataset.i, f = inp.dataset.f;
      s.publics[i][f] = inp.value;
    };
  });
  box.querySelectorAll('[data-del]').forEach(b => {
    b.onclick = () => { s.publics.splice(+b.dataset.del, 1); renderPublics(); };
  });
  if (s.publics.length === 0) {
    const hint = document.createElement('div');
    hint.className = 'meta';
    hint.style.color = 'var(--muted)';
    hint.textContent = '无公网入口：纯本地服务，脚本只做拉起 / 修复 / 本地探活（不校验域名）';
    box.appendChild(hint);
  }
}

document.getElementById('ed-add-pub').onclick = () => {
  cfg.services[selIdx].publics.push({ subdomain: '', healthPath: '/' });
  renderPublics();
};

/* 新增一个无域名映射的本地服务（非内置 key，走脚本的 LOCAL_SERVICE_* 通用托管） */
document.getElementById('btn-add-svc').onclick = () => {
  const key = (prompt('服务 key（英文/数字/-，如 rcm2、nas-web）：') || '').trim();
  if (!key) return;
  if (!/^[a-zA-Z][a-zA-Z0-9_-]*$/.test(key)) return toast('key 只能以字母开头，可含数字、_ -', 'err');
  if (cfg.services.some(s => s.key === key)) return toast('key 已存在', 'err');
  cfg.services.push({
    key, name: key, type: 'docker-compose', enabled: true,
    dir: '', containers: [], command: '',
    localScheme: 'http', localHost: '127.0.0.1', localPort: 0, localHealthPath: '/',
    tmuxSession: '', publics: [],
  });
  selIdx = cfg.services.length - 1;
  renderSvcList(); renderEditor();
  toast('已新增，填好后点「保存」或「应用配置」');
};

function renderExtras() {
  const s = cfg.services[selIdx];
  const box = document.getElementById('ed-extra');
  box.innerHTML = '';
  if (s.key === 'vi') {
    box.innerHTML = `
      <div class="row">
        <div class="field" style="min-width:90px;flex:0 0 90px"><label>Qdrant 端口</label><input id="ex-qport" type="number" value="${s.qdrantPort || 6333}"></div>
        <div class="field"><label>VI_BIN_PATH</label><input id="ex-bin" value="${s.binPath || ''}"></div>
        <div class="field"><label>VI_LOG_DIR</label><input id="ex-logdir" value="${s.logDir || ''}"></div>
      </div>
      <div class="row" style="margin-top:6px">
        <div class="field"><label>VI_STOP_SCRIPT</label><input id="ex-stop" value="${s.stopScript || ''}"></div>
        <div class="field"><label>VI_START_SCRIPT</label><input id="ex-start" value="${s.startScript || ''}"></div>
      </div>`;
  } else if (s.key === 'gp') {
    box.innerHTML = `<div class="row"><div class="field" style="min-width:140px;flex:0 0 140px"><label>GP_PYTHON</label><input id="ex-py" value="${s.python || 'python3'}"></div></div>`;
  }
}

function collectEditor() {
  const s = cfg.services[selIdx];
  s.name = document.getElementById('ed-name').value;
  s.type = document.getElementById('ed-type').value;
  s.dir = document.getElementById('ed-dir').value;
  s.containers = document.getElementById('ed-containers').value.split(',').map(x => x.trim()).filter(Boolean);
  s.command = document.getElementById('ed-command').value;
  s.tmuxSession = document.getElementById('ed-tmux').value;
  s.logFile = document.getElementById('ed-logfile').value;
  s.watchdogLabel = (document.getElementById('ed-watchdog').value || '').trim();
  s.localScheme = document.getElementById('ed-scheme').value;
  s.localHost = document.getElementById('ed-host').value;
  s.localPort = +document.getElementById('ed-port').value || 0;
  s.localHealthPath = document.getElementById('ed-lpath').value;
  if (s.key === 'vi') {
    s.qdrantPort = +document.getElementById('ex-qport')?.value || 6333;
    s.binPath = document.getElementById('ex-bin')?.value || '';
    s.logDir = document.getElementById('ex-logdir')?.value || '';
    s.stopScript = document.getElementById('ex-stop')?.value || '';
    s.startScript = document.getElementById('ex-start')?.value || '';
  }
  if (s.key === 'gp') s.python = document.getElementById('ex-py')?.value || 'python3';
}

async function saveCfg(apply = false) {
  collectEditor();
  collectGlobal();
  try {
    await api('/api/config', { method: 'PUT', body: JSON.stringify(cfg) });
    toast('已保存到 config.json', 'ok');
    if (apply) {
      const r = await api('/api/apply', { method: 'POST' });
      toast(r.ok ? '配置已应用（含隧道 ingress / DNS 同步）' : '应用完成（有告警）', r.ok ? 'ok' : 'warn');
      if (r.tunnelLog) {
        const pre = document.getElementById('ed-preview');
        pre.style.display = '';
        pre.textContent = '[公网入口同步]\n' + r.tunnelLog + '\n\n[shell 配置]\n' + (r.preview || '');
      }
      refreshLaunchd();
    }
  } catch (e) { toast(e.message, 'err'); }
}

document.getElementById('ed-save').onclick = () => saveCfg(false);
document.getElementById('ed-apply').onclick = () => saveCfg(true);
document.getElementById('ed-render').onclick = async () => {
  collectEditor(); collectGlobal();
  try {
    await api('/api/config', { method: 'PUT', body: JSON.stringify(cfg) });
    const r = await api('/api/render');
    const pre = document.getElementById('ed-preview');
    pre.style.display = '';
    pre.textContent = r.preview;
  } catch (e) { toast(e.message, 'err'); }
};

/* ---------- Global ---------- */
const SKIP_DEFS = [
  ['stackOnly', 'STACK_ONLY 跳过 E2E_chat'],
  ['skipBuild', 'SKIP_BUILD 不自动 --build'],
  ['scrcpyOnly', 'SCRCPY_ONLY 跳过 scrcpy'],
  ['strategyOnly', 'STRATEGY_ONLY 跳过 strategy-web'],
  ['qsOnly', 'QS_ONLY 跳过 QuietShield'],
  ['viOnly', 'VI_ONLY 跳过 vi'],
  ['gpOnly', 'GP_ONLY 跳过 gp'],
  ['skipAdb', 'SKIP_ADB 跳过宿主 ADB'],
];

function renderGlobal() {
  if (!cfg) return;
  const g = cfg.global;
  document.getElementById('g-base').value = g.baseDomain || '';
  document.getElementById('g-cfc').value = g.cfContainer || '';
  document.getElementById('g-tid').value = g.tunnelId || '';
  document.getElementById('g-mode').value = g.cfMode || 'container';
  document.getElementById('g-cfg').value = g.cfConfig || '';
  document.getElementById('g-clog').value = g.cfLog || '';
  document.getElementById('g-pid').value = g.cfPidFile || '';
  document.getElementById('g-rlog').value = g.runLog || '';
  document.getElementById('g-interval').value = g.autoFixIntervalSec || 300;

  const box = document.getElementById('g-skips');
  box.innerHTML = '';
  SKIP_DEFS.forEach(([k, label]) => {
    const id = 'sk-' + k;
    const wrap = document.createElement('label');
    wrap.innerHTML = `<input type="checkbox" id="${id}"> ${label}`;
    box.appendChild(wrap);
    document.getElementById(id).checked = !!cfg.skipFlags[k];
  });
}

function collectGlobal() {
  const g = cfg.global;
  g.baseDomain = document.getElementById('g-base').value;
  g.cfContainer = document.getElementById('g-cfc').value;
  g.tunnelId = document.getElementById('g-tid').value;
  g.cfMode = document.getElementById('g-mode').value;
  g.cfConfig = document.getElementById('g-cfg').value;
  g.cfLog = document.getElementById('g-clog').value;
  g.cfPidFile = document.getElementById('g-pid').value;
  g.runLog = document.getElementById('g-rlog').value;
  g.autoFixIntervalSec = +document.getElementById('g-interval').value || 300;
  SKIP_DEFS.forEach(([k]) => {
    cfg.skipFlags[k] = document.getElementById('sk-' + k)?.checked || false;
  });
}

document.getElementById('g-save').onclick = () => saveCfg(false);
document.getElementById('g-apply').onclick = () => saveCfg(true);

/* ---------- Run ---------- */
document.querySelectorAll('[data-act]').forEach(b => {
  b.onclick = async () => {
    const act = b.dataset.act;
    const out = document.getElementById('run-out');
    out.textContent = `⏳ 执行 sh startAllSs.sh ${act} …`;
    b.disabled = true;
    try {
      const r = await api('/api/run', { method: 'POST', body: JSON.stringify({ action: act }) });
      out.textContent = r.output + (r.error ? `\n[exit] ${r.error}` : '');
      toast(r.ok ? `${act} 完成` : `${act} 退出非零`, r.ok ? 'ok' : 'warn');
    } catch (e) { out.textContent = '错误: ' + e.message; toast(e.message, 'err'); }
    finally { b.disabled = false; }
  };
});

let statusBusy = false;
document.getElementById('run-refresh').onclick = function () {
  if (autoTimer) {
    clearInterval(autoTimer); autoTimer = null;
    this.textContent = '⟳ 自动刷新'; toast('已停止自动刷新');
    return;
  }
  const tick = async () => {
    if (statusBusy) return;
    statusBusy = true;
    try {
      const r = await api('/api/status');
      document.getElementById('run-out').textContent = r.output;
    } catch (e) { /* ignore */ }
    finally { statusBusy = false; }
  };
  tick();
  autoTimer = setInterval(tick, 30000);
  this.textContent = '⏹ 停止刷新';
  toast('每 30s 刷新状态');
};

/* ---------- Logs ---------- */
async function refreshLogs() {
  const f = document.getElementById('log-file').value;
  const n = +document.getElementById('log-lines').value || 200;
  try {
    const r = await api(`/api/logs?file=${f}&lines=${n}`);
    document.getElementById('log-out').textContent = r.output || (r.error ? '(空或读取失败: ' + r.error + ')' : '(空)');
  } catch (e) { document.getElementById('log-out').textContent = '错误: ' + e.message; }
}
document.getElementById('log-refresh').onclick = refreshLogs;
document.getElementById('log-file').onchange = refreshLogs;
document.getElementById('log-lines').onchange = refreshLogs;

/* ---------- Launchd ---------- */
async function refreshLaunchd() {
  try {
    const r = await api('/api/launchd');
    const info = r.info || {};
    const state = info.state || 'unknown';
    const dot = document.getElementById('ld-dot');
    dot.className = 'dot ' + (state === 'running' ? 'ok' : (state === 'not running' ? '' : 'warn'));
    document.getElementById('ld-state').textContent = state;
    document.getElementById('ld-interval').textContent = info.startInterval || '?';
    document.getElementById('ld-runs').textContent = info.runs || '?';

    const kv = document.getElementById('ld-kv');
    kv.innerHTML = '';
    const rows = [
      ['Label', info.label || 'com.51pwn.startallss'],
      ['State', info.state],
      ['Runs', info.runs],
      ['Last exit code', info.lastExitCode],
      ['Active count', info.activeCount],
      ['StartInterval', info.startInterval + 's'],
      ['target', r.info.target || ''],
    ];
    rows.forEach(([k, v]) => {
      kv.insertAdjacentHTML('beforeend', `<div class="k">${k}</div><div>${v ?? ''}</div>`);
    });
    if (info.raw) {
      kv.insertAdjacentHTML('beforeend', `<div class="k" style="grid-column:1/-1;margin-top:6px">launchctl print（原始）</div>`);
      kv.insertAdjacentHTML('beforeend', `<pre class="out" style="grid-column:1/-1">${info.raw}</pre>`);
    }
  } catch (e) { /* header may be offline */ }
}

document.getElementById('btn-kick').onclick = async () => {
  try { const r = await api('/api/launchd?action=kickstart', { method: 'POST' }); toast('已触发: ' + (r.log || ''), r.ok ? 'ok' : 'err'); }
  catch (e) { toast(e.message, 'err'); }
};
document.getElementById('btn-reload').onclick = async () => {
  try { const r = await api('/api/launchd?action=reload', { method: 'POST' }); toast('重载: ' + (r.log || ''), r.ok ? 'ok' : 'err'); refreshLaunchd(); }
  catch (e) { toast(e.message, 'err'); }
};
document.getElementById('ld-kick2').onclick = document.getElementById('btn-kick').onclick;
document.getElementById('ld-reload2').onclick = document.getElementById('btn-reload').onclick;

/* ---------- 启动 ---------- */
loadCfg().catch(e => toast('加载配置失败: ' + e.message, 'err'));
setInterval(refreshLaunchd, 10000);

const $ = (s) => document.querySelector(s);
const esc = (t) => String(t ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
let token = localStorage.getItem('sidr_token');
let agents = [];
let timer;
let latest = ''; // GitHub 최신 버전
const prevVer = {};
const PH = { checking: '새 버전 확인 중', downloading: '내려받는 중', verifying: '파일 검증 중', installing: '설치 중', restarting: '다시 시작하는 중' };
function verNewer(a, b) {
  const p = (v) => String(v || '').replace(/^v/, '').split('.').map((n) => parseInt(n) || 0);
  const x = p(a), y = p(b);
  for (let i = 0; i < 3; i++) if ((x[i] || 0) !== (y[i] || 0)) return (x[i] || 0) > (y[i] || 0);
  return false;
}
async function loadLatest() {
  try {
    const r = await fetch('https://api.github.com/repos/min2786/sidremote/releases/latest');
    if (r.ok) latest = (await r.json()).tag_name || '';
  } catch {}
}

async function api(path, opts = {}) {
  const r = await fetch(path, {
    ...opts,
    headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + token, ...(opts.headers || {}) },
    body: opts.body ? JSON.stringify(opts.body) : undefined,
  });
  if (r.status === 401 && path !== '/api/login') { logout(); throw new Error('로그인이 필요합니다'); }
  const data = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(data.error || '요청 실패 (' + r.status + ')');
  return data;
}

function toast(msg) {
  const t = document.createElement('div');
  t.className = 'toast'; t.textContent = msg;
  document.body.appendChild(t);
  setTimeout(() => { t.style.opacity = 0; setTimeout(() => t.remove(), 300); }, 2200);
}

function showLogin() {
  $('#appView').hidden = true; $('#loginView').hidden = false;
  $('#lu').focus();
}

async function showApp() {
  try {
    const me = await api('/api/me');
    $('#who').textContent = me.username + ' 님';
    $('#defaultPwBanner').hidden = !me.isDefault;
  } catch { return; }
  $('#loginView').hidden = true; $('#appView').hidden = false;
  loadLatest().then(render);
  setInterval(loadLatest, 10 * 60 * 1000);
  loadTurn();
  clearTimeout(timer);
  pollLoop();
}

// 빠른 중계(TURN) 설정 상태 — 방화벽 뒤 PC 도 빠르게 연결되는지
async function loadTurn() {
  const el = $('#turnSt');
  try {
    const r = await api('/api/ice');
    el.className = 'turn-st ' + (r.turn ? 'ok' : 'bad');
    el.textContent = r.turn ? '빠른 중계(TURN) 정상' : '빠른 중계(TURN) 꺼짐';
    el.title = r.turn ? '방화벽 뒤의 컴퓨터도 서버 중계 대신 빠른 연결을 씁니다.'
      : (r.why || '') + '\nCloudflare → Workers → sidremote → Settings → Runtime variables 에 TURN_KEY_ID, TURN_KEY_API_TOKEN 을 Secret 으로 넣어 주세요.';
    el.hidden = false;
  } catch { el.hidden = true; }
}

// 카드 아래 진단 줄: 접속 중이면 지금 상태, 아니면 최근 접속 품질
function diagLine(a) {
  const l = (a.live || [])[0];
  if (l) {
    const codec = l.codec === 'JPEG' ? '기존 방식(JPEG)' : l.codec;
    const slow = l.transport === '중계';
    return `<div class="diag live ${slow ? 'warn' : ''}" title="${slow ? '서버 중계는 느립니다. 빠른 중계(TURN) 설정을 확인하세요.' : ''}"><i></i>${esc(l.transport)} · ${esc(codec)} · ${l.fps} fps</div>`;
  }
  if (a.lastStats) return `<div class="diag" title="${esc(a.lastStats.detail)}">최근 접속 ${ago(a.lastStats.at)} · ${esc(a.lastStats.detail)}</div>`;
  return '';
}

function logout() {
  token = null; localStorage.removeItem('sidr_token'); clearTimeout(timer); showLogin();
}

$('#loginForm').onsubmit = async (e) => {
  e.preventDefault();
  $('#loginErr').textContent = '';
  try {
    const r = await fetch('/api/login', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ username: $('#lu').value.trim(), password: $('#lp').value }) });
    const d = await r.json();
    if (!r.ok) throw new Error(d.error);
    token = d.token; localStorage.setItem('sidr_token', token);
    $('#lp').value = '';
    showApp();
  } catch (err) { $('#loginErr').textContent = err.message; }
};
$('#logout').onclick = logout;

// 탭
function setTab(name) {
  document.querySelectorAll('nav [data-tab]').forEach((b) => b.classList.toggle('active', b.dataset.tab === name));
  $('#tab-pcs').hidden = name !== 'pcs';
  $('#tab-admins').hidden = name !== 'admins';
  $('#tab-audit').hidden = name !== 'audit';
  if (name === 'admins') loadAdmins();
  if (name === 'audit') { fillAuditFilters(); loadAudit(); }
}
document.querySelectorAll('[data-tab]').forEach((b) => (b.onclick = () => setTab(b.dataset.tab)));
document.querySelectorAll('[data-goto]').forEach((b) => (b.onclick = () => setTab(b.dataset.goto)));

// ---- 원격 컴퓨터 ----
const pcIcon = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"><rect x="3" y="4" width="18" height="12" rx="2"/><path d="M8 20h8M12 16v4"/></svg>`;

function ago(ts) {
  if (!ts) return '-';
  const s = (Date.now() - ts) / 1000;
  if (s < 60) return '방금 전';
  if (s < 3600) return Math.floor(s / 60) + '분 전';
  if (s < 86400) return Math.floor(s / 3600) + '시간 전';
  return Math.floor(s / 86400) + '일 전';
}
const fmtId = (id) => id.replace(/(.{4})(?=.)/g, '$1 ');

async function loadAgents() {
  try { agents = await api('/api/agents'); } catch { return; }
  for (const a of agents) {
    if (prevVer[a.id] && a.version && prevVer[a.id] !== a.version && verNewer(a.version, prevVer[a.id])) toast(`${a.name} → v${a.version.replace(/^v/, '')} 업데이트 완료`);
    if (a.version) prevVer[a.id] = a.version;
  }
  render();
}
// 업데이트 진행 중인 컴퓨터가 있으면 1초마다, 평소엔 4초마다 갱신 (탭이 안 보일 땐 쉼)
function pollLoop() {
  clearTimeout(timer);
  if (document.hidden) return;
  loadAgents().finally(() => {
    if (!token) return;
    const busy = agents.some((a) => a.update && PH[a.update.phase]);
    clearTimeout(timer);
    timer = setTimeout(pollLoop, busy ? 1000 : 4000);
  });
}
document.addEventListener('visibilitychange', () => { if (!document.hidden && token) pollLoop(); });

// 내용이 바뀌었을 때만 다시 그림 (4초마다 깜빡이거나 마우스 올린 상태가 풀리지 않게)
function setHTML(el, html) { if (el._html !== html) { el._html = html; el.innerHTML = html; } }

function render() {
  const q = $('#search').value.trim().toLowerCase();
  const list = agents.filter((a) => !q || a.name.toLowerCase().includes(q) || a.id.toLowerCase().includes(q.replace(/\s/g, '')));
  const pending = list.filter((a) => !a.approved);
  const ok = list.filter((a) => a.approved);

  setHTML($('#pending'), pending.length ? `<div class="section-title">승인 대기 (${pending.length}) — 새로 설치된 컴퓨터입니다. 우리 회사 컴퓨터가 맞는지 확인 후 승인하세요.</div>
    <div class="grid" style="margin-bottom:10px">${pending.map(card).join('')}</div><div class="section-title">등록된 컴퓨터</div>` : '');
  setHTML($('#pcGrid'), ok.length ? ok.map(card).join('') :
    `<div class="empty" style="grid-column:1/-1">아직 등록된 컴퓨터가 없습니다.<br>원격 제어할 컴퓨터에 <b>SID Remote</b> 프로그램을 설치하면 여기에 나타납니다.</div>`);
}

function card(a) {
  let badge = a.online ? `<span class="badge on">온라인</span>` : `<span class="badge">오프라인 · ${ago(a.lastSeen)}</span>`;
  if (!a.approved) badge = `<span class="badge wait">승인 대기</span>`;
  else if (a.updateRequired) badge = `<span class="badge req" title="${esc(a.minVersion)} 이상이 필요합니다">업데이트 필요</span>`;
  else if (a.online && a.viewers) badge = `<span class="badge busy">접속 중 ${a.viewers}</span>`;
  const main = !a.approved
    ? `<button class="primary grow" data-act="approve" data-id="${a.id}">승인</button>`
    : a.updateRequired
    ? `<button class="grow" disabled title="프로그램이 오래되어 접속할 수 없습니다. 먼저 업데이트하세요.">원격 접속 불가 · 업데이트 필요</button>`
    : `<button class="primary grow" data-act="connect" data-id="${a.id}" ${a.online ? '' : 'disabled'}>원격 접속</button>`;
  const u = a.update;
  let updHtml = '';
  if (u && PH[u.phase] && a.online) {
    let pct = null;
    if (u.phase === 'downloading' && u.total > 0) pct = Math.min(100, Math.round((u.received / u.total) * 100));
    if (['verifying', 'installing', 'restarting'].includes(u.phase)) pct = 100;
    updHtml = `<div class="upd"><div class="pbar"><div class="pfill ${pct === null ? 'ind' : ''}" style="width:${pct ?? 0}%"></div></div>
      <div class="ptext"><span>${esc(u.version || '')} ${PH[u.phase]}</span><span>${pct !== null ? pct + '%' : ''}</span></div></div>`;
  } else if (u && (u.phase === 'error' || u.phase === 'waiting') && a.online) {
    updHtml = `<div class="upd-msg ${u.phase}">${esc(u.message)}</div>`;
  } else if (a.approved && a.online && ((latest && a.version && a.version !== 'dev' && verNewer(latest, a.version)) || a.updateRequired)) {
    updHtml = `<button class="upd-btn" data-act="update" data-id="${a.id}" ${a.viewers ? 'disabled title="원격 제어 중에는 업데이트할 수 없습니다"' : ''}>⬆ ${esc(latest || '최신 버전')} 로 업데이트</button>`;
  }
  return `<div class="pc ${a.online ? '' : 'offline'}">
    <div class="head"><div class="ico">${pcIcon}</div>
      <div style="min-width:0;flex:1"><div class="name" title="${esc(a.name)}">${esc(a.name)}</div>
      <div class="meta">ID <b>${fmtId(a.id)}</b>${a.mode === 'user' && a.approved ? '<span class="mode-user" title="기본 모드: 잠금 화면·UAC·관리자 권한 창은 제어할 수 없습니다. 그 컴퓨터의 SID Remote 설정 화면에서 [전체 기능 설치]를 누르면 해결됩니다.">기본 모드</span>' : ''}</div></div></div>
    <div style="display:flex;justify-content:space-between;align-items:center">${badge}<span class="meta">${a.approved && latest && a.version && verNewer(latest, a.version) ? '<span class="dot-new" title="새 버전 있음"></span>' : ''}v${esc((a.version || '-').replace(/^v/, ''))}${a.ip ? ' · ' + esc(a.ip) : ''}</span></div>
    ${diagLine(a)}
    ${updHtml}
    <div class="actions">${main}
      ${a.approved && a.online ? `<button data-act="log" data-id="${a.id}" title="이 컴퓨터의 프로그램 기록(로그) 받기 — 문제가 생겼을 때 원인 확인용">로그</button>` : ''}
      <button data-act="rename" data-id="${a.id}" title="이름 변경">✎</button>
      <button class="danger" data-act="delete" data-id="${a.id}" title="삭제">🗑</button></div>
  </div>`;
}

$('#search').oninput = render;
document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-act]');
  if (!b) return;
  const a = agents.find((x) => x.id === b.dataset.id);
  if (!a) return;
  try {
    if (b.dataset.act === 'connect') {
      window.open('/viewer.html?id=' + encodeURIComponent(a.id), 'sidr_' + a.id);
    } else if (b.dataset.act === 'update') {
      await api('/api/agents/' + a.id + '/update', { method: 'POST' });
      toast(a.name + ' 업데이트를 시작합니다');
      clearTimeout(timer); pollLoop();
    } else if (b.dataset.act === 'approve') {
      await api('/api/agents/' + a.id, { method: 'POST', body: { approved: true } });
      toast(a.name + ' 승인됨'); loadAgents();
    } else if (b.dataset.act === 'log') {
      b.disabled = true; b.textContent = '받는 중…';
      try {
        const r = await fetch('/api/agents/' + a.id + '/log', { headers: { Authorization: 'Bearer ' + token } });
        if (!r.ok) throw new Error((await r.json().catch(() => ({}))).error || '로그를 받지 못했습니다 (' + r.status + ')');
        const url = URL.createObjectURL(await r.blob());
        const d = new Date(), pad = (n) => String(n).padStart(2, '0');
        const link = document.createElement('a');
        link.href = url;
        link.download = `SIDRemote-${a.name.replace(/[\\/:*?"<>|]/g, '_')}-${d.getFullYear()}${pad(d.getMonth() + 1)}${pad(d.getDate())}-${pad(d.getHours())}${pad(d.getMinutes())}.log`;
        document.body.appendChild(link); link.click(); link.remove();
        setTimeout(() => URL.revokeObjectURL(url), 5000);
      } finally { b.disabled = false; b.textContent = '로그'; }
    } else if (b.dataset.act === 'rename') {
      const n = prompt('컴퓨터 이름', a.name);
      if (n && n.trim()) { await api('/api/agents/' + a.id, { method: 'POST', body: { name: n.trim() } }); loadAgents(); }
    } else if (b.dataset.act === 'delete') {
      if (confirm(`'${a.name}' 컴퓨터를 목록에서 삭제할까요?\n(프로그램이 계속 실행 중이면 다시 '승인 대기'로 나타납니다)`)) {
        await api('/api/agents/' + a.id, { method: 'DELETE' }); loadAgents();
      }
    }
  } catch (err) { toast(err.message); }
});

// ---- 관리자 ----
async function loadAdmins() {
  try {
    const list = await api('/api/admins');
    const me = $('#who').textContent.replace(' 님', '');
    $('#adminRows').innerHTML = list.map((x) => `<tr><td><b>${esc(x.username)}</b>${x.username === me ? ' <span class="badge on">나</span>' : ''}</td>
      <td>${new Date(x.created).toLocaleDateString('ko-KR')}</td>
      <td style="text-align:right"><button data-reset-admin="${esc(x.username)}">비밀번호 재설정</button>${x.username === me ? '' : `<button class="danger" data-del-admin="${esc(x.username)}">삭제</button>`}</td></tr>`).join('');
  } catch (err) { toast(err.message); }
}
document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-del-admin]');
  if (!b) return;
  if (!confirm(b.dataset.delAdmin + ' 계정을 삭제할까요?')) return;
  try { await api('/api/admins/' + encodeURIComponent(b.dataset.delAdmin), { method: 'DELETE' }); loadAdmins(); } catch (err) { toast(err.message); }
});
// 비밀번호 재설정 창
let resetTarget = '';
document.addEventListener('click', (e) => {
  const b = e.target.closest('[data-reset-admin]');
  if (!b) return;
  resetTarget = b.dataset.resetAdmin;
  $('#resetUser').textContent = "'" + resetTarget + "'";
  $('#resetForm').reset(); $('#rpErr').textContent = '';
  $('#rp1').type = $('#rp2').type = 'password';
  $('#resetModal').hidden = false;
  $('#rp1').focus();
});
$('#rpCancel').onclick = () => ($('#resetModal').hidden = true);
$('#rpShow').onchange = (e) => ($('#rp1').type = $('#rp2').type = e.target.checked ? 'text' : 'password');
$('#resetForm').onsubmit = async (e) => {
  e.preventDefault();
  const p1 = $('#rp1').value, p2 = $('#rp2').value;
  if (p1 !== p2) { $('#rpErr').textContent = '두 비밀번호가 일치하지 않습니다.'; return; }
  if (/[ㄱ-ㅎㅏ-ㅣ가-힣]/.test(p1)) { $('#rpErr').textContent = '한글이 들어 있습니다. 한/영 키를 확인하세요.'; return; }
  try {
    const d = await api('/api/admins/' + encodeURIComponent(resetTarget) + '/password', { method: 'POST', body: { password: p1 } });
    if (d.token) { token = d.token; localStorage.setItem('sidr_token', token); }
    $('#resetModal').hidden = true;
    toast(`'${resetTarget}' 비밀번호를 변경했습니다`);
    if (resetTarget === $('#who').textContent.replace(' 님', '')) $('#defaultPwBanner').hidden = !d.isDefault;
  } catch (err) { $('#rpErr').textContent = err.message; }
};

// 로그인 입력 도움말: 한글 입력·Caps Lock 경고
$('#lpShow').onchange = (e) => ($('#lp').type = e.target.checked ? 'text' : 'password');
function loginHint(e) {
  const hangul = /[ㄱ-ㅎㅏ-ㅣ가-힣]/.test($('#lu').value + $('#lp').value);
  const caps = e && e.getModifierState && e.getModifierState('CapsLock');
  $('#loginHint').textContent = hangul ? '한글이 입력되어 있습니다. 한/영 키를 확인하세요.' : caps ? 'Caps Lock 이 켜져 있습니다.' : '';
}
['keyup', 'input'].forEach((ev) => { $('#lu').addEventListener(ev, loginHint); $('#lp').addEventListener(ev, loginHint); });

$('#pwForm').onsubmit = async (e) => {
  e.preventDefault();
  const m = $('#pwMsg'); m.className = 'err'; m.textContent = '';
  if ($('#pwNew').value !== $('#pwNew2').value) { m.textContent = '새 비밀번호 확인이 일치하지 않습니다.'; return; }
  if (/[ㄱ-ㅎㅏ-ㅣ가-힣]/.test($('#pwNew').value)) { m.textContent = '한글이 들어 있습니다. 한/영 키를 확인하세요.'; return; }
  try {
    const d = await api('/api/password', { method: 'POST', body: { current: $('#pwCur').value, next: $('#pwNew').value } });
    token = d.token; localStorage.setItem('sidr_token', token);
    m.className = 'err ok'; m.textContent = '비밀번호를 변경했습니다.';
    e.target.reset(); $('#defaultPwBanner').hidden = true;
  } catch (err) { m.textContent = err.message; }
};
$('#addForm').onsubmit = async (e) => {
  e.preventDefault();
  const m = $('#addMsg'); m.className = 'err'; m.textContent = '';
  try {
    if (/[ㄱ-ㅎㅏ-ㅣ가-힣]/.test($('#addU').value + $('#addP').value)) throw new Error('한글이 들어 있습니다. 한/영 키를 확인하세요.');
    await api('/api/admins', { method: 'POST', body: { username: $('#addU').value.trim(), password: $('#addP').value } });
    m.className = 'err ok'; m.textContent = '추가했습니다.'; e.target.reset(); loadAdmins();
  } catch (err) { m.textContent = err.message; }
};

token ? showApp() : showLogin();


// ---- 접속 기록 ----
const ACT = {
  'login': ['로그인', ''], 'login-fail': ['로그인 실패', 'bad'],
  'session-start': ['원격 접속 시작', 'session'], 'session-end': ['원격 접속 종료', 'session'], 'auth-fail': ['컴퓨터 비밀번호 틀림', 'bad'],
  'session-stats': ['접속 품질', 'session'],
  'file-upload': ['파일 보냄', 'file'], 'file-download': ['파일 받음', 'file'],
  'reboot': ['다시 시작', 'power'], 'cad': ['Ctrl+Alt+Del', 'power'],
  'agent-register': ['새 컴퓨터 설치', 'manage'], 'agent-approve': ['컴퓨터 승인', 'manage'], 'agent-rename': ['컴퓨터 이름 변경', 'manage'],
  'agent-delete': ['컴퓨터 삭제', 'manage'], 'agent-update': ['업데이트 요청', 'manage'], 'agent-log': ['로그 받기', 'manage'],
  'admin-add': ['관리자 추가', 'manage'], 'admin-delete': ['관리자 삭제', 'manage'], 'password': ['비밀번호 변경', 'manage'],
};
let auditRows = [];
function auditQuery(extra = {}) {
  const q = new URLSearchParams();
  const days = Number($('#afRange').value);
  if (days) {
    const d = new Date(); d.setHours(0, 0, 0, 0); d.setDate(d.getDate() - (days - 1));
    q.set('from', d.getTime());
  }
  if ($('#afKind').value) q.set('action', $('#afKind').value);
  if ($('#afAgent').value) q.set('agent', $('#afAgent').value);
  if ($('#afUser').value) q.set('user', $('#afUser').value);
  for (const [k, v] of Object.entries(extra)) q.set(k, v);
  return '/api/audit?' + q;
}
async function fillAuditFilters() {
  const sel = $('#afAgent'), cur = sel.value;
  sel.innerHTML = '<option value="">모든 컴퓨터</option>' + agents.map((a) => `<option value="${esc(a.id)}">${esc(a.name)}</option>`).join('');
  sel.value = cur;
  try {
    const admins = await api('/api/admins');
    const us = $('#afUser'), cu = us.value;
    us.innerHTML = '<option value="">모든 관리자</option>' + admins.map((x) => `<option>${esc(x.username)}</option>`).join('');
    us.value = cu;
  } catch {}
}
function fmtTime(ts) {
  const d = new Date(ts);
  const p = (n) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}
function auditRow(r) {
  const [label, cls] = ACT[r.action] || [r.action, ''];
  return `<tr><td class="t">${fmtTime(r.ts)}</td><td>${esc(r.user || '-')}</td><td>${esc(r.agent_name || (r.agent ? fmtId(r.agent) : '-'))}</td>
    <td><span class="act ${cls}">${esc(label)}</span><span class="det">${esc(r.detail || '')}</span></td><td class="ip">${esc(r.ip || '')}</td></tr>`;
}
let auditPage = 1, auditTotal = 0;
const afSize = $('#afSize');
try { const v = localStorage.getItem('sidr_audit_size'); if (['10', '30', '50', '100'].includes(v)) afSize.value = v; } catch {}
function pageSize() { return Number(afSize.value) || 30; }
async function loadAudit(page = 1) {
  try {
    const size = pageSize();
    const res = await api(auditQuery({ limit: size, offset: (page - 1) * size, paged: 1 }));
    auditRows = res.rows || [];
    auditTotal = res.total || 0;
    const last = Math.max(1, Math.ceil(auditTotal / size));
    if (page > last && auditTotal) return loadAudit(last);
    auditPage = page;
    $('#auditRows').innerHTML = auditRows.length ? auditRows.map(auditRow).join('')
      : '<tr><td colspan="5" style="text-align:center;color:var(--muted);padding:40px">기록이 없습니다</td></tr>';
    renderPager(last, size);
  } catch (err) { toast(err.message); }
}
function renderPager(last, size) {
  $('#afPager').hidden = auditTotal === 0;
  const from = (auditPage - 1) * size + 1, to = Math.min(auditPage * size, auditTotal);
  $('#afInfo').textContent = `총 ${auditTotal.toLocaleString()}건 · ${from.toLocaleString()}–${to.toLocaleString()}`;
  // 1 … 4 5 [6] 7 8 … 20
  const nums = new Set([1, last]);
  for (let i = auditPage - 2; i <= auditPage + 2; i++) if (i >= 1 && i <= last) nums.add(i);
  const list = [...nums].sort((a, b) => a - b);
  let html = `<button data-p="${auditPage - 1}" ${auditPage <= 1 ? 'disabled' : ''} title="이전">‹</button>`;
  let prev = 0;
  for (const n of list) {
    if (n - prev > 1) html += '<span class="gap">…</span>';
    html += `<button data-p="${n}" class="${n === auditPage ? 'on' : ''}">${n}</button>`;
    prev = n;
  }
  html += `<button data-p="${auditPage + 1}" ${auditPage >= last ? 'disabled' : ''} title="다음">›</button>`;
  $('#afPages').innerHTML = html;
}
$('#afPages').onclick = (e) => {
  const b = e.target.closest('button[data-p]');
  if (!b || b.disabled || b.classList.contains('on')) return;
  loadAudit(Number(b.dataset.p)).then(() => $('#tab-audit table.audit').scrollIntoView({ block: 'start', behavior: 'smooth' }));
};
afSize.onchange = () => { try { localStorage.setItem('sidr_audit_size', afSize.value); } catch {} loadAudit(1); };
['#afRange', '#afKind', '#afAgent', '#afUser'].forEach((id) => ($(id).onchange = () => loadAudit(1)));
$('#afCsv').onclick = async () => {
  try {
    const rows = await api(auditQuery({ limit: 5000 }));
    const q = (v) => '"' + String(v ?? '').replace(/"/g, '""') + '"';
    const lines = [['시간', '관리자', '컴퓨터', '컴퓨터 ID', '종류', '내용', 'IP'].map(q).join(',')]
      .concat(rows.map((r) => [fmtTime(r.ts), r.user, r.agent_name, r.agent, (ACT[r.action] || [r.action])[0], r.detail, r.ip].map(q).join(',')));
    const blob = new Blob(['\ufeff' + lines.join('\r\n')], { type: 'text/csv;charset=utf-8' });
    const a = document.createElement('a');
    a.href = URL.createObjectURL(blob);
    a.download = `SID-Remote-접속기록-${fmtTime(Date.now()).slice(0, 10)}.csv`;
    a.click();
  } catch (err) { toast(err.message); }
};

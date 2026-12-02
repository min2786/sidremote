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
  clearTimeout(timer);
  pollLoop();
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
  if (name === 'admins') loadAdmins();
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
// 업데이트 진행 중인 컴퓨터가 있으면 1초마다, 평소엔 4초마다 갱신
function pollLoop() {
  loadAgents().finally(() => {
    if (!token) return;
    const busy = agents.some((a) => a.update && PH[a.update.phase]);
    timer = setTimeout(pollLoop, busy ? 1000 : 4000);
  });
}

function render() {
  const q = $('#search').value.trim().toLowerCase();
  const list = agents.filter((a) => !q || a.name.toLowerCase().includes(q) || a.id.toLowerCase().includes(q.replace(/\s/g, '')));
  const pending = list.filter((a) => !a.approved);
  const ok = list.filter((a) => a.approved);

  $('#pending').innerHTML = pending.length ? `<div class="section-title">승인 대기 (${pending.length}) — 새로 설치된 컴퓨터입니다. 우리 회사 컴퓨터가 맞는지 확인 후 승인하세요.</div>
    <div class="grid" style="margin-bottom:10px">${pending.map(card).join('')}</div><div class="section-title">등록된 컴퓨터</div>` : '';
  $('#pcGrid').innerHTML = ok.length ? ok.map(card).join('') :
    `<div class="empty" style="grid-column:1/-1">아직 등록된 컴퓨터가 없습니다.<br>원격 제어할 컴퓨터에 <b>SID Remote</b> 프로그램을 설치하면 여기에 나타납니다.</div>`;
}

function card(a) {
  let badge = a.online ? `<span class="badge on">온라인</span>` : `<span class="badge">오프라인 · ${ago(a.lastSeen)}</span>`;
  if (!a.approved) badge = `<span class="badge wait">승인 대기</span>`;
  else if (a.online && a.viewers) badge = `<span class="badge busy">접속 중 ${a.viewers}</span>`;
  const main = !a.approved
    ? `<button class="primary grow" data-act="approve" data-id="${a.id}">승인</button>`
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
  } else if (a.approved && a.online && latest && a.version && a.version !== 'dev' && verNewer(latest, a.version)) {
    updHtml = `<button class="upd-btn" data-act="update" data-id="${a.id}" ${a.viewers ? 'disabled title="원격 제어 중에는 업데이트할 수 없습니다"' : ''}>⬆ ${esc(latest)} 로 업데이트</button>`;
  }
  return `<div class="pc ${a.online ? '' : 'offline'}">
    <div class="head"><div class="ico">${pcIcon}</div>
      <div style="min-width:0;flex:1"><div class="name" title="${esc(a.name)}">${esc(a.name)}</div>
      <div class="meta">ID <b>${fmtId(a.id)}</b></div></div></div>
    <div style="display:flex;justify-content:space-between;align-items:center">${badge}<span class="meta">${a.approved && latest && a.version && verNewer(latest, a.version) ? '<span class="dot-new" title="새 버전 있음"></span>' : ''}v${esc((a.version || '-').replace(/^v/, ''))}${a.ip ? ' · ' + esc(a.ip) : ''}</span></div>
    ${updHtml}
    <div class="actions">${main}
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

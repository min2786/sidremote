const $ = (s) => document.querySelector(s);
const esc = (t) => String(t ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
let token = localStorage.getItem('sidr_token');
let agents = [];
let timer;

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
  loadAgents();
  clearInterval(timer);
  timer = setInterval(loadAgents, 4000);
}

function logout() {
  token = null; localStorage.removeItem('sidr_token'); clearInterval(timer); showLogin();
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
  render();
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
  return `<div class="pc ${a.online ? '' : 'offline'}">
    <div class="head"><div class="ico">${pcIcon}</div>
      <div style="min-width:0;flex:1"><div class="name" title="${esc(a.name)}">${esc(a.name)}</div>
      <div class="meta">ID <b>${fmtId(a.id)}</b></div></div></div>
    <div style="display:flex;justify-content:space-between;align-items:center">${badge}<span class="meta">v${esc(a.version || '-')}${a.ip ? ' · ' + esc(a.ip) : ''}</span></div>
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
      <td style="text-align:right">${x.username === me ? '' : `<button class="danger" data-del-admin="${esc(x.username)}">삭제</button>`}</td></tr>`).join('');
  } catch (err) { toast(err.message); }
}
document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-del-admin]');
  if (!b) return;
  if (!confirm(b.dataset.delAdmin + ' 계정을 삭제할까요?')) return;
  try { await api('/api/admins/' + encodeURIComponent(b.dataset.delAdmin), { method: 'DELETE' }); loadAdmins(); } catch (err) { toast(err.message); }
});
$('#pwForm').onsubmit = async (e) => {
  e.preventDefault();
  const m = $('#pwMsg'); m.className = 'err'; m.textContent = '';
  if ($('#pwNew').value !== $('#pwNew2').value) { m.textContent = '새 비밀번호 확인이 일치하지 않습니다.'; return; }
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
    await api('/api/admins', { method: 'POST', body: { username: $('#addU').value.trim(), password: $('#addP').value } });
    m.className = 'err ok'; m.textContent = '추가했습니다.'; e.target.reset(); loadAdmins();
  } catch (err) { m.textContent = err.message; }
};

token ? showApp() : showLogin();

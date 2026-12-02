// SID Remote 뷰어: WebRTC P2P 우선, 실패 시 서버 중계로 자동 전환
const $ = (s) => document.querySelector(s);
const esc = (t) => String(t ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const token = localStorage.getItem('sidr_token');
const agentId = new URLSearchParams(location.search).get('id');
const canvas = $('#screen');
const ctx = canvas.getContext('2d', { alpha: false, desynchronized: true });
const ICE = [{ urls: ['stun:stun.cloudflare.com:3478', 'stun:stun.l.google.com:19302'] }];

let ws, pc, dcVideo, dcCtl;
let transport = 'none'; // p2p | relay
let authed = false;
let closedByUser = false;
let screenInfo = { w: 1280, h: 720, mode: 'single', index: 0, monitors: [] };
let fit = true;
let pcName = '';

// ---------- 오버레이 ----------
function overlay(html) {
  $('#overlay').hidden = !html;
  if (html) $('#ovBox').innerHTML = `<img src="/logo-light.png" alt="sid">` + html;
}
function busy(msg) { overlay(`<h2>${esc(msg)}</h2><div class="spinner"></div><p>${esc(pcName)}</p>`); }
function fail(msg, retry = true) {
  overlay(`<h2>연결할 수 없습니다</h2><p>${esc(msg)}</p>${retry ? '<button class="primary" id="ovRetry">다시 연결</button>' : ''}<button id="ovBack">목록으로</button>`);
  if (retry) $('#ovRetry').onclick = () => location.reload();
  $('#ovBack').onclick = () => { if (window.opener) window.close(); location.href = '/'; };
}
function askPassword(err) {
  overlay(`<h2>${esc(pcName || '원격 컴퓨터')}</h2>
    <p>이 컴퓨터의 SID Remote에 설정된<br>접속 비밀번호를 입력하세요.</p>
    <form id="pwf"><input type="password" id="pw" autocomplete="off" autofocus required>
    <div class="err">${esc(err || '')}</div>
    <button class="primary">접속</button></form><button id="ovBack">취소</button>`);
  $('#pw').focus();
  $('#pwf').onsubmit = (e) => { e.preventDefault(); wsSend({ t: 'auth', password: $('#pw').value }); busy('확인 중'); };
  $('#ovBack').onclick = () => { if (window.opener) window.close(); location.href = '/'; };
}
function toast(msg) {
  const t = document.createElement('div');
  t.className = 'toast'; t.textContent = msg;
  document.body.appendChild(t);
  setTimeout(() => { t.style.opacity = 0; setTimeout(() => t.remove(), 300); }, 2400);
}

// ---------- 전송 ----------
function wsSend(o) { if (ws && ws.readyState === 1) ws.send(JSON.stringify(o)); }
function send(o) {
  if (transport === 'p2p' && dcCtl && dcCtl.readyState === 'open') dcCtl.send(JSON.stringify(o));
  else wsSend(o);
}

function setTransport(t) {
  transport = t;
  updateChip();
}
function updateChip() {
  const t = transport, short = document.body.classList.contains('fs');
  const c = $('#chipMode');
  c.className = 'chip ' + t;
  c.textContent = t === 'p2p' ? (short ? '● P2P' : '● 직접 연결(P2P)') : t === 'relay' ? (short ? '● 중계' : '● 서버 중계') : '연결 중';
  c.title = t === 'p2p' ? '두 컴퓨터가 직접 연결되어 가장 빠릅니다' : t === 'relay' ? '네트워크 환경 때문에 서버를 거쳐 전송 중입니다' : '';
}

function connect() {
  if (!token) { location.href = '/'; return; }
  if (!agentId) { fail('컴퓨터 ID가 없습니다.', false); return; }
  busy('서버에 연결 중');
  const proto = location.protocol === 'https:' ? 'wss' : 'ws';
  ws = new WebSocket(`${proto}://${location.host}/ws/viewer?token=${encodeURIComponent(token)}&agent=${encodeURIComponent(agentId)}`);
  ws.binaryType = 'arraybuffer';
  ws.onmessage = (e) => {
    if (typeof e.data !== 'string') { if (transport === 'relay') onVideo(e.data); return; }
    const m = JSON.parse(e.data);
    onMessage(m);
  };
  ws.onclose = (e) => {
    if (closedByUser) return;
    if (e.code === 1006 && !authed) { fail('서버에 연결하지 못했습니다. 로그인이 만료되었을 수 있습니다.'); return; }
    if (transport !== 'p2p') fail('원격 연결이 종료되었습니다.');
  };
}

function onMessage(m) {
  switch (m.t) {
    case 'ready':
      pcName = m.name; $('#pcName').textContent = m.name; document.title = m.name + ' - SID Remote';
      busy('원격 컴퓨터 응답 대기 중');
      break;
    case 'hello':
      if (authed) break;
      if (!m.hasPassword) fail('원격 컴퓨터에 접속 비밀번호가 설정되어 있지 않습니다. 해당 컴퓨터의 트레이 아이콘 → 설정에서 비밀번호를 먼저 지정하세요.', false);
      else askPassword();
      break;
    case 'auth':
      if (!m.ok) { askPassword(m.error); break; }
      authed = true;
      busy('화면을 불러오는 중');
      startRTC();
      break;
    case 'answer':
      pc && pc.setRemoteDescription(m.sdp).catch(() => {});
      break;
    case 'ice':
      pc && m.cand && pc.addIceCandidate(m.cand).catch(() => {});
      break;
    case 'error':
      fail(m.error, false);
      break;
    case 'agent-offline':
      if (transport !== 'p2p') fail('원격 컴퓨터가 오프라인이 되었습니다.');
      break;
    case 'bye':
      if (!closedByUser) { closedByUser = true; fail('원격 컴퓨터에서 연결을 종료했습니다.'); }
      break;
    case 'pong':
      rtt = performance.now() - m.n;
      break;
    case 'toast':
      toast(m.text);
      break;
    case 'clip':
      navigator.clipboard.writeText(m.text || '').then(() => toast('원격 클립보드를 내 컴퓨터에 복사했습니다'), () => prompt('원격 클립보드 내용 (복사해서 사용하세요)', m.text));
      break;
  }
}

// ---------- WebRTC ----------
let relayTimer;
async function startRTC() {
  try {
    pc = new RTCPeerConnection({ iceServers: ICE });
    dcVideo = pc.createDataChannel('video', { ordered: true });
    dcVideo.binaryType = 'arraybuffer';
    dcCtl = pc.createDataChannel('ctl', { ordered: true });
    dcVideo.onmessage = (e) => { if (transport === 'p2p') onVideo(e.data); };
    dcVideo.onopen = () => { clearTimeout(relayTimer); setTransport('p2p'); afterConnected(); };
    dcCtl.onmessage = (e) => onMessage(JSON.parse(e.data));
    pc.onicecandidate = (e) => { if (e.candidate) wsSend({ t: 'ice', cand: e.candidate.toJSON() }); };
    pc.onconnectionstatechange = () => {
      if ((pc.connectionState === 'failed' || pc.connectionState === 'disconnected') && transport === 'p2p') {
        if (ws && ws.readyState === 1) useRelay(); else if (!closedByUser) fail('연결이 끊어졌습니다.');
      }
    };
    const offer = await pc.createOffer();
    await pc.setLocalDescription(offer);
    wsSend({ t: 'offer', sdp: pc.localDescription });
    relayTimer = setTimeout(() => { if (transport !== 'p2p') useRelay(); }, 6000);
  } catch (e) {
    useRelay();
  }
}
function useRelay() {
  if (transport === 'relay') return;
  setTransport('relay');
  wsSend({ t: 'relay' });
  afterConnected();
}
let connectedOnce = false;
function afterConnected() {
  overlay(null);
  canvas.focus();
  if (connectedOnce) { send({ t: 'refresh' }); return; }
  connectedOnce = true;
  const saved = JSON.parse(localStorage.getItem('sidr_view_' + agentId) || 'null');
  if (saved) send({ t: 'view', mode: saved.mode, index: saved.index });
  const q = localStorage.getItem('sidr_quality');
  if (q) send({ t: 'quality', quality: q });
}

// ---------- 화면 그리기 ----------
let pending = [];
let chain = Promise.resolve();
let frames = 0, bytes = 0, rtt = 0;

function onVideo(buf) {
  bytes += buf.byteLength;
  const dv = new DataView(buf);
  const type = dv.getUint8(0);
  if (type === 1) {
    const x = dv.getUint16(1, true), y = dv.getUint16(3, true);
    const blob = new Blob([new Uint8Array(buf, 9)], { type: 'image/jpeg' });
    pending.push(createImageBitmap(blob).then((bm) => ({ x, y, bm }), () => null));
  } else if (type === 2) {
    const id = dv.getUint32(1, true);
    const list = pending; pending = [];
    chain = chain.then(() => Promise.all(list)).then((tiles) => {
      for (const t of tiles) { if (!t) continue; ctx.drawImage(t.bm, t.x, t.y); t.bm.close(); }
      frames++;
      send({ t: 'ack', f: id });
    });
  } else if (type === 3) {
    const info = JSON.parse(new TextDecoder().decode(new Uint8Array(buf, 1)));
    chain = chain.then(() => applyScreen(info));
  }
}

function applyScreen(info) {
  screenInfo = info;
  if (canvas.width !== info.w || canvas.height !== info.h) {
    canvas.width = info.w; canvas.height = info.h;
  }
  ctx.fillStyle = '#000'; ctx.fillRect(0, 0, info.w, info.h);
  $('#quality').value = info.quality;
  localStorage.setItem('sidr_view_' + agentId, JSON.stringify({ mode: info.mode, index: info.index }));
  renderMonitors();
  layout();
}

function renderMonitors() {
  const mons = screenInfo.monitors || [];
  const multi = mons.length > 1;
  $('#btnAll').hidden = $('#btnSingle').hidden = $('#btnPrev').hidden = $('#btnNext').hidden = !multi;
  $('#monMap').hidden = !multi;
  $('#btnSingle').classList.toggle('on', screenInfo.mode === 'single');
  $('#btnAll').classList.toggle('on', screenInfo.mode === 'all');
  if (!multi) return;
  const maxX = Math.max(...mons.map((m) => m.x + m.w)), maxY = Math.max(...mons.map((m) => m.y + m.h));
  const s = 30 / maxY;
  const width = Math.max(30, maxX * s);
  $('#monMap').innerHTML = `<div class="mm" style="width:${width}px">` + mons.map((m, i) => {
    const sel = screenInfo.mode === 'all' || i === screenInfo.index;
    return `<div class="m ${sel ? 'sel' : ''}" data-mon="${i}" title="모니터 ${i + 1}${m.primary ? ' (주 모니터)' : ''} · ${m.w}×${m.h}"
      style="left:${m.x * s}px;top:${m.y * s}px;width:${m.w * s - 2}px;height:${m.h * s - 2}px">${i + 1}</div>`;
  }).join('') + '</div>';
}
$('#monMap').onclick = (e) => {
  const m = e.target.closest('[data-mon]');
  if (m) setView('single', Number(m.dataset.mon));
};
function setView(mode, index = screenInfo.index) {
  const n = (screenInfo.monitors || []).length || 1;
  index = ((index % n) + n) % n;
  send({ t: 'view', mode, index });
}
$('#btnSingle').onclick = () => setView('single');
$('#btnAll').onclick = () => setView('all');
$('#btnPrev').onclick = () => setView('single', screenInfo.mode === 'all' ? 0 : screenInfo.index - 1);
$('#btnNext').onclick = () => setView('single', screenInfo.mode === 'all' ? 0 : screenInfo.index + 1);

function layout() {
  const stage = $('#stage');
  stage.classList.toggle('native', !fit);
  if (!fit) { canvas.style.width = canvas.width + 'px'; canvas.style.height = canvas.height + 'px'; return; }
  const W = stage.clientWidth, H = stage.clientHeight;
  const s = Math.min(W / canvas.width, H / canvas.height);
  canvas.style.width = Math.floor(canvas.width * s) + 'px';
  canvas.style.height = Math.floor(canvas.height * s) + 'px';
}
window.addEventListener('resize', layout);
$('#btnFit').onclick = () => {
  fit = !fit;
  $('#btnFit').classList.toggle('on', fit);
  $('#fitLabel').textContent = fit ? '맞춤' : '원본';
  layout();
};
$('#quality').onchange = (e) => { localStorage.setItem('sidr_quality', e.target.value); send({ t: 'quality', quality: e.target.value }); };
$('#btnRefresh').onclick = () => send({ t: 'refresh' });
$('#btnClose').onclick = () => {
  closedByUser = true;
  send({ t: 'close' });
  setTimeout(() => { try { pc && pc.close(); ws && ws.close(); } catch {} }, 100);
  setTransport('none');
  overlay(`<h2>연결을 끊었습니다</h2><p>${esc(pcName)}</p><button class="primary" id="ovRetry">다시 연결</button><button id="ovBack">목록으로</button>`);
  $('#ovRetry').onclick = () => location.reload();
  $('#ovBack').onclick = () => { if (window.opener) window.close(); location.href = '/'; };
};
// ---------- 전체 화면 ----------
let pinned = false, hideTimer = null;
const isFs = () => document.body.classList.contains('fs');
function showFsBar() {
  if (!isFs()) return;
  $('#bar').classList.remove('away');
  $('#fsHandle').hidden = true;
  scheduleFsHide();
}
function scheduleFsHide() {
  clearTimeout(hideTimer);
  if (!isFs() || pinned) return;
  hideTimer = setTimeout(() => {
    if (!isFs() || pinned || $('#bar').matches(':hover') || document.activeElement === $('#quality')) { scheduleFsHide(); return; }
    $('#bar').classList.add('away');
    $('#fsHandle').hidden = false;
  }, 2000);
}
$('#btnFull').onclick = async () => {
  if (document.fullscreenElement) { document.exitFullscreen(); return; }
  try {
    await document.documentElement.requestFullscreen({ navigationUI: 'hide' });
    try { await navigator.keyboard.lock(); } catch {}
  } catch {
    toast('이 브라우저에서는 전체 화면을 사용할 수 없습니다');
  }
};
document.addEventListener('fullscreenchange', () => {
  const on = !!document.fullscreenElement;
  document.body.classList.toggle('fs', on);
  $('#btnFull').classList.toggle('on', on);
  $('#btnFull').title = on ? '전체 화면 끝내기' : '전체 화면 (Win, Alt+Tab 등 단축키도 원격으로 전달 · Esc 길게 누르면 해제)';
  $('#fullLabel').textContent = on ? '전체 화면 끝내기' : '전체 화면';
  if (on) {
    setBar(false);
    $('#bar').classList.remove('away');
    scheduleFsHide();
  } else {
    clearTimeout(hideTimer);
    $('#bar').classList.remove('away');
    $('#fsHandle').hidden = true;
    try { navigator.keyboard.unlock(); } catch {}
  }
  updateChip();
  setTimeout(layout, 60);
});
// 마우스를 화면 맨 위로 올리면 막대가 내려옴
document.addEventListener('pointermove', (e) => {
  if (!isFs()) return;
  if (e.clientY <= 6 || $('#bar').contains(e.target)) showFsBar();
}, { passive: true });
$('#bar').addEventListener('pointerenter', () => { if (isFs()) clearTimeout(hideTimer); });
$('#bar').addEventListener('pointerleave', () => scheduleFsHide());
$('#fsHandle').onclick = showFsBar;
$('#btnPin').onclick = () => {
  pinned = !pinned;
  $('#btnPin').classList.toggle('on', pinned);
  $('#btnPin').title = pinned ? '막대 고정 해제' : '막대 고정 (자동으로 숨기지 않음)';
  if (pinned) clearTimeout(hideTimer); else scheduleFsHide();
};
function setBar(hidden) {
  $('#bar').classList.toggle('collapsed', hidden);
  $('#handle').hidden = !hidden;
  $('#stage').classList.toggle('full', hidden);
  setTimeout(layout, 220);
}
$('#btnHide').onclick = () => setBar(true);
$('#handle').onclick = () => setBar(false);

// 클립보드
$('#btnClipSend').onclick = async () => {
  let text;
  try { text = await navigator.clipboard.readText(); } catch { text = prompt('원격 컴퓨터로 보낼 텍스트를 붙여넣으세요'); }
  if (text) send({ t: 'clip-set', text });
};
$('#btnClipGet').onclick = () => send({ t: 'clip-get' });

// ---------- 입력 ----------
const live = () => authed && transport !== 'none' && $('#overlay').hidden;
function norm(e) {
  const r = canvas.getBoundingClientRect();
  return { x: (e.clientX - r.left) / r.width, y: (e.clientY - r.top) / r.height };
}
let moveTimer = null, lastMove = null, lastMoveSent = 0;
function flushMove() {
  moveTimer = null;
  if (lastMove) { send({ t: 'mm', ...lastMove }); lastMove = null; lastMoveSent = performance.now(); }
}
canvas.addEventListener('pointermove', (e) => {
  if (!live()) return;
  lastMove = norm(e);
  const dt = performance.now() - lastMoveSent;
  if (dt >= 8) flushMove();
  else if (!moveTimer) moveTimer = setTimeout(flushMove, 8 - dt);
});
canvas.addEventListener('pointerdown', (e) => {
  if (!live()) return;
  e.preventDefault();
  canvas.focus();
  canvas.setPointerCapture(e.pointerId);
  flushMove();
  send({ t: 'mb', b: e.button, down: true, ...norm(e) });
});
canvas.addEventListener('pointerup', (e) => {
  if (!live()) return;
  e.preventDefault();
  flushMove();
  send({ t: 'mb', b: e.button, down: false, ...norm(e) });
});
canvas.addEventListener('contextmenu', (e) => e.preventDefault());
canvas.addEventListener('auxclick', (e) => e.preventDefault());
let wheelAcc = { x: 0, y: 0 }, wheelTimer = null;
canvas.addEventListener('wheel', (e) => {
  if (!live()) return;
  e.preventDefault();
  const k = e.deltaMode === 1 ? 40 : e.deltaMode === 2 ? 800 : 1.2;
  wheelAcc.x += e.deltaX * k; wheelAcc.y += e.deltaY * k;
  if (!wheelTimer) wheelTimer = setTimeout(() => {
    wheelTimer = null;
    const dx = Math.round(wheelAcc.x), dy = Math.round(wheelAcc.y);
    wheelAcc = { x: 0, y: 0 };
    if (dx || dy) send({ t: 'wh', dx, dy });
  }, 16);
}, { passive: false });

window.addEventListener('keydown', (e) => {
  if (!live()) return;
  if (e.target.tagName === 'INPUT' || e.target.tagName === 'SELECT') return;
  // 모니터 전환 단축키 (로컬 처리)
  if (e.ctrlKey && e.altKey && (e.code === 'ArrowLeft' || e.code === 'ArrowRight')) {
    e.preventDefault();
    $(e.code === 'ArrowLeft' ? '#btnPrev' : '#btnNext').click();
    return;
  }
  e.preventDefault();
  send({ t: 'key', code: e.code, down: true });
});
window.addEventListener('keyup', (e) => {
  if (!live()) return;
  if (e.target.tagName === 'INPUT' || e.target.tagName === 'SELECT') return;
  e.preventDefault();
  send({ t: 'key', code: e.code, down: false });
});
// 창을 벗어나면 눌린 키 모두 해제 (키 눌림 고착 방지)
window.addEventListener('blur', () => { if (live()) send({ t: 'release' }); });
document.addEventListener('visibilitychange', () => { if (document.hidden && live()) send({ t: 'release' }); });

// ---------- 상태 표시 ----------
setInterval(() => {
  if (transport === 'none') return;
  send({ t: 'ping', n: performance.now() });
  const kbps = Math.round((bytes * 8) / 1000 / 2);
  const rate = kbps > 1000 ? (kbps / 1000).toFixed(1) + ' Mbps' : kbps + ' kbps';
  $('#chipStats').textContent = `${Math.round(frames / 2)} fps · ${Math.round(rtt)} ms · ${rate}`;
  $('#chipStats').title = `화면 ${canvas.width}×${canvas.height} · 초당 화면 갱신 · 왕복 지연 · 전송량`;
  frames = 0; bytes = 0;
}, 2000);

window.addEventListener('beforeunload', () => { closedByUser = true; send({ t: 'close' }); });
setTransport('none');

// 휴대폰·태블릿: 아직 최적화되지 않아 접속 막음
function isMobile() {
  const ua = navigator.userAgent;
  if (navigator.userAgentData && navigator.userAgentData.mobile) return true;
  if (/Android|iPhone|iPad|iPod|Mobile|Windows Phone/i.test(ua)) return true;
  return /Macintosh/.test(ua) && navigator.maxTouchPoints > 1; // iPadOS
}
if (isMobile()) {
  closedByUser = true;
  overlay(`<h2>모바일 접속 안내</h2>
    <p>원격 제어 화면은 아직 휴대폰·태블릿에 최적화되지 않았습니다.<br>클릭, 키보드 입력 등이 제대로 동작하지 않을 수 있으니<br><b>PC에서 접속해 주세요.</b></p>
    <button class="primary" id="ovExit">접속 종료</button>`);
  $('#ovExit').onclick = () => { if (window.opener) window.close(); location.href = '/'; };
} else {
  connect();
}

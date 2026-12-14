// SID Remote 뷰어: WebRTC P2P 우선, 실패 시 서버 중계로 자동 전환
const $ = (s) => document.querySelector(s);
const esc = (t) => String(t ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const token = localStorage.getItem('sidr_token');
const agentId = new URLSearchParams(location.search).get('id');
const canvas = $('#screen');
const ctx = canvas.getContext('2d', { alpha: false, desynchronized: true });
const vid = $('#vscreen');           // 하드웨어 영상(H.264/H.265/AV1)
let videoMode = false, videoLabel = '', gotScreen = false;
const disp = () => (videoMode ? vid : canvas); // 지금 보이는 화면 요소
const ICE = [{ urls: ['stun:stun.cloudflare.com:3478', 'stun:stun.l.google.com:19302'] }];

let ws, pc, dcVideo, dcCtl, dcFile;
let caps = [];           // 원격 컴퓨터가 지원하는 기능
let savedPw = null;      // 자동 재연결용 (이 탭 메모리에만)
let reconnecting = false;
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
  $('#pwf').onsubmit = (e) => { e.preventDefault(); savedPw = $('#pw').value; wsSend({ t: 'auth', password: savedPw }); busy('확인 중'); };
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
  updateCodecChip();
}
function updateChip() {
  const t = transport, short = document.body.classList.contains('fs');
  const c = $('#chipMode');
  c.className = 'chip ' + t;
  const p2pLabel = viaTurn ? (short ? '● TURN' : '● 빠른 중계(TURN)') : (short ? '● P2P' : '● 직접 연결(P2P)');
  c.textContent = t === 'p2p' ? p2pLabel : t === 'relay' ? (short ? '● 중계' : '● 서버 중계') : '연결 중';
  c.title = t === 'p2p' ? (viaTurn ? '방화벽 때문에 Cloudflare TURN 을 거치지만 UDP 라 빠릅니다' : '두 컴퓨터가 직접 연결되어 가장 빠릅니다')
    : t === 'relay' ? '네트워크 환경 때문에 서버를 거쳐 전송 중입니다\n' + turnStatus() : '';
}

function turnStatus() {
  if (!iceCfg) return 'TURN: 확인 전';
  if (iceCfg.turn) return 'TURN: 설정됨 (그래도 연결 실패 — 원격 PC 쪽 방화벽/프로그램 확인 필요)';
  return 'TURN: 사용 안 됨 — ' + (iceCfg.why || '서버 응답 없음');
}
function updateCodecChip() {
  const c = $('#chipCodec');
  if (!gotScreen) { c.hidden = true; return; }
  c.hidden = false;
  if (videoMode) {
    c.className = 'chip codec';
    c.textContent = videoLabel;
    c.title = '하드웨어 영상 압축으로 전송 중';
  } else {
    c.className = 'chip codec tile';
    c.textContent = 'JPEG 타일';
    c.title = transport === 'relay' ? '서버 중계 연결에서는 하드웨어 영상을 쓰지 않습니다 (P2P/TURN 에서만 사용)\n' + turnStatus()
      : screenInfo.mode === 'all' ? '"모두 보기"에서는 하드웨어 영상을 쓰지 않습니다 — "한 화면씩"으로 바꾸면 사용됩니다'
      : '하드웨어 영상을 쓸 수 없는 상태입니다 (원격 PC 버전 1.3.0 미만, 잠금/관리자 화면, 또는 인코더 없음)';
  }
}

function connect() {
  if (!token) { location.href = '/'; return; }
  if (!agentId) { fail('컴퓨터 ID가 없습니다.', false); return; }
  busy('서버에 연결 중');
  const myWs = openWs();
  ws.onclose = (e) => {
    if (closedByUser || myWs !== ws) return;
    if (e.code === 1006 && !authed && !reconnecting) { fail('서버에 연결하지 못했습니다. 로그인이 만료되었을 수 있습니다.'); return; }
    // 네트워크가 끊긴 경우 자동으로 다시 연결
    if (transport !== 'p2p' || reconnecting) autoReconnect('연결이 끊어져 다시 연결하는 중');
  };
}

// 서버와의 WebSocket (처음 연결·다시 연결 공용)
function openWs() {
  const proto = location.protocol === 'https:' ? 'wss' : 'ws';
  ws = new WebSocket(`${proto}://${location.host}/ws/viewer?token=${encodeURIComponent(token)}&agent=${encodeURIComponent(agentId)}`);
  ws.binaryType = 'arraybuffer';
  ws.onmessage = (e) => {
    if (typeof e.data !== 'string') {
      const t = new Uint8Array(e.data, 0, 1)[0];
      if (t >= 20) onFileMsg(e.data); else if (transport === 'relay') onVideo(e.data);
      return;
    }
    onMessage(JSON.parse(e.data));
  };
  return ws;
}

function onMessage(m) {
  switch (m.t) {
    case 'ready':
      pcName = m.name; $('#pcName').textContent = m.name; document.title = m.name + ' - SID Remote';
      busy('원격 컴퓨터 응답 대기 중');
      break;
    case 'hello':
      if (authed) break;
      caps = m.caps || [];
      if (m.hasPassword && savedPw) { wsSend({ t: 'auth', password: savedPw }); busy('다시 연결하는 중'); break; }
      if (!m.hasPassword) fail('원격 컴퓨터에 접속 비밀번호가 설정되어 있지 않습니다. 해당 컴퓨터의 트레이 아이콘 → 설정에서 비밀번호를 먼저 지정하세요.', false);
      else askPassword();
      break;
    case 'auth':
      if (!m.ok) { savedPw = null; askPassword(m.error); break; }
      authed = true;
      reconnecting = false; reconnectTries = 0;
      caps = m.caps || caps;
      applyCaps();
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
      if (m.code === 'update-required') { closedByUser = true; clearInterval(waitTimer); fail(m.error, false); break; }
      if (reconnecting || waitTimer) { waitForAgent(); break; }
      fail(m.error, false);
      break;
    case 'agent-offline':
      if (transport !== 'p2p') waitForAgent('원격 컴퓨터가 오프라인이 되었습니다');
      break;
    case 'rebooting':
      startRebootWait();
      break;
    case 'bye':
      if (waitTimer || reconnecting) break;
      if (!closedByUser) { closedByUser = true; fail('원격 컴퓨터에서 연결을 종료했습니다.'); }
      break;
    case 'pong':
      rtt = performance.now() - m.n;
      break;
    case 'cursor':
      canvas.style.cursor = vid.style.cursor = /^[a-z-]+$/.test(m.c || '') ? m.c : 'default';
      break;
    case 'qlevel':
      qLevelName = m.name || '';
      qAuto = !!m.auto;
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
let iceCfg = null, vReceiver = null;
// 이 브라우저가 재생할 수 있는 영상 규격 (H.265 는 크롬·사파리에서 GPU 가 있을 때만 나옴)
function videoCodecs() {
  if (localStorage.getItem('sidr_novideo')) return [];
  const caps = (window.RTCRtpReceiver && RTCRtpReceiver.getCapabilities && RTCRtpReceiver.getCapabilities('video')) || { codecs: [] };
  const names = new Set(caps.codecs.map((c) => c.mimeType.toLowerCase()));
  const out = [];
  if (names.has('video/av1')) out.push('AV1');
  if (names.has('video/h265')) out.push('H265');
  if (names.has('video/h264')) out.push('H264');
  return out;
}
async function startRTC(retry = false) {
  try {
    // 서버에서 STUN/TURN 정보 받기 (TURN 이 있으면 방화벽 뒤에서도 UDP 중계)
    if (!iceCfg) {
      let why = '';
      try {
        const r = await fetch('/api/ice', { headers: { Authorization: 'Bearer ' + token }, cache: 'no-store' });
        iceCfg = await r.json();
        if (!r.ok) why = '서버 오류 ' + r.status + (iceCfg && iceCfg.error ? ' · ' + iceCfg.error : '');
      } catch (e) { why = '서버 요청 실패 · ' + (e && e.message || e); }
      if (!iceCfg || !iceCfg.iceServers) iceCfg = { iceServers: ICE, turn: false, why };
      else if (!iceCfg.turn && !iceCfg.why) iceCfg.why = '서버가 이전 버전 (잠시 후 Ctrl+F5)';
    }
    pc = new RTCPeerConnection({ iceServers: iceCfg.iceServers });
    pcStartedAt = Date.now();
    const myPc = pc; // 다시 시도하면서 바뀐 이전 연결의 이벤트는 무시
    dcVideo = pc.createDataChannel('video', { ordered: true });
    dcVideo.binaryType = 'arraybuffer';
    dcCtl = pc.createDataChannel('ctl', { ordered: true });
    // 하드웨어 영상 받기 (원격 PC 가 지원하면 이걸로, 아니면 기존 방식)
    pc.addTransceiver('video', { direction: 'recvonly' });
    pc.ontrack = (e) => {
      try { e.receiver.jitterBufferTarget = 0; } catch {}   // 재생 대기 최소화 (지연 ↓)
      try { e.receiver.playoutDelayHint = 0; } catch {}
      vid.srcObject = new MediaStream([e.track]);
      vid.play().catch(() => {});
      vReceiver = e.receiver;
    };
    dcFile = pc.createDataChannel('file', { ordered: true });
    dcFile.binaryType = 'arraybuffer';
    dcFile.bufferedAmountLowThreshold = 1 << 20;
    dcFile.onmessage = (e) => onFileMsg(e.data);
    dcVideo.onmessage = (e) => { if (transport === 'p2p') onVideo(e.data); };
    dcVideo.onopen = () => {
      if (pc !== myPc) return;
      clearTimeout(relayTimer); clearTimeout(p2pRetryTimer); p2pRetries = 0;
      const upgraded = transport === 'relay';
      setTransport('p2p'); afterConnected(); checkRoute();
      if (upgraded) toast('빠른 연결(P2P)로 바뀌었습니다');
    };
    dcCtl.onmessage = (e) => onMessage(JSON.parse(e.data));
    pc.onicecandidate = (e) => { if (e.candidate) wsSend({ t: 'ice', cand: e.candidate.toJSON() }); };
    pc.onconnectionstatechange = () => {
      if (pc !== myPc) return;
      const st = pc.connectionState;
      if ((st === 'failed' || st === 'disconnected') && transport === 'p2p') {
        if (ws && ws.readyState === 1) { useRelay(); scheduleP2PRetry(); } else if (!closedByUser) autoReconnect('연결이 끊어져 다시 연결하는 중');
      } else if (st === 'failed' && !retry) {
        // P2P 가 안 되면 기다리지 말고 바로 중계로 보여주고, 뒤에서 P2P 를 다시 시도
        clearTimeout(relayTimer); useRelay(); scheduleP2PRetry();
      } else if (st === 'failed') {
        scheduleP2PRetry();
      }
    };
    const offer = await pc.createOffer();
    await pc.setLocalDescription(offer);
    wsSend({ t: 'offer', sdp: pc.localDescription, ice: iceCfg.iceServers, vcodecs: videoCodecs() });
    if (retry) return;
    // P2P 를 오래 기다리지 않고 먼저 중계로 화면을 띄움. P2P 가 늦게라도 열리면 그때 자동으로 바뀜
    relayTimer = setTimeout(() => { if (transport !== 'p2p') { useRelay(); scheduleP2PRetry(); } }, iceCfg.turn ? 4000 : 2500);
  } catch (e) {
    if (!retry) useRelay();
    scheduleP2PRetry();
  }
}

// 중계로 보는 중에 P2P 를 다시 시도 (10초, 20초, 40초, 1분, 이후 2분마다). 늦게 열리는 P2P 를 끊지 않게 첫 시도는 넉넉히
let p2pRetryTimer = null, p2pRetries = 0, pcStartedAt = 0;
function scheduleP2PRetry(ms) {
  clearTimeout(p2pRetryTimer);
  if (closedByUser) return;
  if (!ms) ms = ([10, 20, 40, 60][p2pRetries++] || 120) * 1000;
  p2pRetryTimer = setTimeout(() => {
    if (closedByUser || transport !== 'relay' || !authed || !ws || ws.readyState !== 1) return;
    // 아직 연결을 찾는 중이면(느린 TURN 등) 시작한 지 15초까지는 끊지 않고 기다림
    const age = Date.now() - pcStartedAt;
    if (pc && ['new', 'connecting'].includes(pc.connectionState) && age < 15000) { scheduleP2PRetry(15000 - age); return; }
    try { pc && pc.close(); } catch {}
    startRTC(true);
  }, ms);
}
// 직접 연결인지, TURN 중계를 거치는지 확인해서 표시
let viaTurn = false;
async function checkRoute() {
  try {
    const stats = await pc.getStats();
    let pair = null;
    stats.forEach((r) => { if (r.type === 'transport' && r.selectedCandidatePairId) pair = stats.get(r.selectedCandidatePairId); });
    if (!pair) stats.forEach((r) => { if (r.type === 'candidate-pair' && r.nominated && r.state === 'succeeded') pair = r; });
    if (!pair) return;
    const l = stats.get(pair.localCandidateId), rr = stats.get(pair.remoteCandidateId);
    viaTurn = (l && l.candidateType === 'relay') || (rr && rr.candidateType === 'relay');
    updateChip();
  } catch {}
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
  disp().focus();
  if (connectedOnce) { send({ t: 'refresh' }); return; }
  connectedOnce = true;
  const saved = JSON.parse(localStorage.getItem('sidr_view_' + agentId) || 'null');
  if (saved) send({ t: 'view', mode: saved.mode, index: saved.index });
  send({ t: 'quality', quality: localStorage.getItem('sidr_quality') || 'auto' });
}

// ---------- 화면 그리기 ----------
let pending = [];
let chain = Promise.resolve();
let frames = 0, bytes = 0, rtt = 0;
let qLevelName = '', qAuto = false;

function onVideo(buf) {
  const dv = new DataView(buf);
  if (dv.getUint8(0) !== 4) return onMsg(dv, 0, buf.byteLength);
  // 중계 모드: 한 화면 분량이 메시지 하나로 묶여 옴 (복사 없이 위치만 넘김)
  let o = 1;
  while (o + 4 <= buf.byteLength) {
    const len = dv.getUint32(o, true);
    onMsg(dv, o + 4, len);
    o += 4 + len;
  }
}

function onMsg(dv, off, len) {
  const type = dv.getUint8(off);
  bytes += len;
  if (type === 1 || type === 5) {
    // 1: 빠른 JPEG, 5: 멈춘 부분을 선명하게 다시 보낸 무손실 조각
    const x = dv.getUint16(off + 1, true), y = dv.getUint16(off + 3, true);
    const blob = new Blob([new Uint8Array(dv.buffer, off + 9, len - 9)], { type: type === 5 ? 'image/png' : 'image/jpeg' });
    pending.push(createImageBitmap(blob).then((bm) => ({ x, y, bm }), () => null));
  } else if (type === 2) {
    const id = dv.getUint32(off + 1, true);
    const list = pending; pending = [];
    chain = chain.then(() => Promise.all(list)).then((tiles) => {
      for (const t of tiles) { if (!t) continue; ctx.drawImage(t.bm, t.x, t.y); t.bm.close(); }
      frames++;
      send({ t: 'ack', f: id });
    });
  } else if (type === 3) {
    const info = JSON.parse(new TextDecoder().decode(new Uint8Array(dv.buffer, off + 1, len - 1)));
    chain = chain.then(() => applyScreen(info));
  }
}

function applyScreen(info) {
  screenInfo = info; gotScreen = true;
  videoMode = !!info.video;
  videoLabel = info.video || '';
  updateCodecChip();
  vid.hidden = !videoMode;
  canvas.hidden = videoMode;
  if (videoMode) { vid.width = info.w; vid.height = info.h; }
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
  const w = screenInfo.w || canvas.width, h = screenInfo.h || canvas.height;
  for (const el of [canvas, vid]) {
    if (!fit) { el.style.width = w + 'px'; el.style.height = h + 'px'; continue; }
    const W = stage.clientWidth, H = stage.clientHeight;
    const s = Math.min(W / w, H / h);
    el.style.width = Math.floor(w * s) + 'px';
    el.style.height = Math.floor(h * s) + 'px';
  }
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
  const r = disp().getBoundingClientRect();
  return { x: (e.clientX - r.left) / r.width, y: (e.clientY - r.top) / r.height };
}
let moveTimer = null, lastMove = null, lastMoveSent = 0;
function flushMove() {
  moveTimer = null;
  if (lastMove) { send({ t: 'mm', ...lastMove }); lastMove = null; lastMoveSent = performance.now(); }
}
for (const el of [canvas, vid]) {
el.addEventListener('pointermove', (e) => {
  if (!live()) return;
  lastMove = norm(e);
  const gap = transport === 'relay' ? 33 : 8;
  const dt = performance.now() - lastMoveSent;
  if (dt >= gap) flushMove();
  else if (!moveTimer) moveTimer = setTimeout(flushMove, gap - dt);
});
el.addEventListener('pointerdown', (e) => {
  if (!live()) return;
  e.preventDefault();
  el.focus();
  el.setPointerCapture(e.pointerId);
  flushMove();
  send({ t: 'mb', b: e.button, down: true, ...norm(e) });
});
el.addEventListener('pointerup', (e) => {
  if (!live()) return;
  e.preventDefault();
  flushMove();
  send({ t: 'mb', b: e.button, down: false, ...norm(e) });
});
el.addEventListener('contextmenu', (e) => e.preventDefault());
el.addEventListener('auxclick', (e) => e.preventDefault());
let wheelAcc = { x: 0, y: 0 }, wheelTimer = null;
el.addEventListener('wheel', (e) => {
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
}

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
let vPrev = null;
async function videoStats() {
  if (!vReceiver) return null;
  try {
    const st = await vReceiver.getStats();
    let r = null;
    st.forEach((x) => { if (x.type === 'inbound-rtp' && x.kind === 'video') r = x; });
    if (!r) return null;
    const cur = { t: performance.now(), frames: r.framesDecoded || 0, lost: r.packetsLost || 0, recv: r.packetsReceived || 0, bytes: r.bytesReceived || 0 };
    const p = vPrev; vPrev = cur;
    if (!p) return null;
    const sec = (cur.t - p.t) / 1000, dl = cur.lost - p.lost, dr = cur.recv - p.recv;
    return { vfps: (cur.frames - p.frames) / sec, loss: dl + dr > 0 ? (dl / (dl + dr)) * 100 : 0, kbps: ((cur.bytes - p.bytes) * 8) / 1000 / sec };
  } catch { return null; }
}
setInterval(async () => {
  if (transport === 'none') return;
  send({ t: 'ping', n: performance.now() });
  if (videoMode) {
    const v = await videoStats();
    if (v) {
      send({ t: 'vstats', vfps: v.vfps, loss: v.loss, kbps: v.kbps });   // 원격 PC 가 비트레이트 자동 조절
      const rate = v.kbps > 1000 ? (v.kbps / 1000).toFixed(1) + ' Mbps' : Math.round(v.kbps) + ' kbps';
      $('#chipStats').textContent = `${Math.round(v.vfps)} fps · ${Math.round(rtt)} ms · ${rate}${v.loss > 0.5 ? ' · 손실 ' + v.loss.toFixed(1) + '%' : ''}`;
      $('#chipStats').title = `하드웨어 영상 ${videoLabel} · 화면 ${screenInfo.w}×${screenInfo.h}`;
    }
    frames = 0; bytes = 0;
    return;
  }
  vPrev = null;
  const kbps = Math.round((bytes * 8) / 1000 / 2);
  const rate = kbps > 1000 ? (kbps / 1000).toFixed(1) + ' Mbps' : kbps + ' kbps';
  $('#chipStats').textContent = `${Math.round(frames / 2)} fps · ${Math.round(rtt)} ms · ${rate}${qAuto && qLevelName ? ' · 자동: ' + qLevelName : ''}`;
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

// ---------- 자동 재연결 ----------
let reconnectTries = 0, reconnectTimer = null;
function teardown() {
  const old = ws;
  ws = null;
  try { old && old.close(); } catch {}
  try { pc && pc.close(); } catch {}
  pc = dcVideo = dcCtl = dcFile = null;
  clearTimeout(p2pRetryTimer); p2pRetries = 0;
  authed = false;
  setTransport('none');
  pending = [];
  failAllTransfers('연결이 끊어져 중단되었습니다');
}
function autoReconnect(msg) {
  if (closedByUser) return;
  if (!savedPw) { fail('원격 연결이 종료되었습니다.'); return; }
  reconnecting = true;
  teardown();
  reconnectTries++;
  if (reconnectTries > 8) { reconnecting = false; fail('다시 연결하지 못했습니다. 네트워크를 확인해 주세요.'); return; }
  overlay(`<h2>${esc(msg)}</h2><div class="spinner"></div><p>${esc(pcName)} · ${reconnectTries}번째 시도</p><button id="ovStop">그만하기</button>`);
  $('#ovStop').onclick = () => { closedByUser = true; clearTimeout(reconnectTimer); location.href = '/'; };
  clearTimeout(reconnectTimer);
  reconnectTimer = setTimeout(connect2, Math.min(1000 * reconnectTries, 5000));
}
function connect2() {
  if (closedByUser) return;
  const myWs = openWs();
  ws.onclose = () => { if (!closedByUser && myWs === ws && !authed && !waitTimer) autoReconnect('다시 연결하는 중'); };
}

// 원격 컴퓨터가 다시 켜질 때까지 기다렸다가 자동 연결
let waitTimer = null, waitStart = 0, sawOffline = false;
function waitForAgent(msg = '원격 컴퓨터를 기다리는 중', isReboot = false) {
  if (closedByUser || waitTimer) return;
  reconnecting = true;
  teardown();
  waitStart = Date.now(); sawOffline = isReboot ? false : true;
  const tick = async () => {
    const sec = Math.round((Date.now() - waitStart) / 1000);
    const hint = sec > 150 ? (caps.includes('secure')
      ? '<p class="err">시간이 오래 걸리고 있습니다. 컴퓨터가 업데이트 중이거나 꺼졌을 수 있습니다.</p>'
      : '<p class="err">기본 모드에서는 Windows에 로그인해야 연결됩니다. 원격 컴퓨터가 로그인 화면에서 멈춰 있을 수 있습니다.</p>') : '';
    overlay(`<h2>${esc(msg)}</h2><div class="spinner"></div><p>${esc(pcName)} · ${Math.floor(sec / 60)}:${String(sec % 60).padStart(2, '0')}<br>다시 켜지면 자동으로 연결합니다</p>${hint}<button id="ovStop">그만 기다리기</button>`);
    $('#ovStop').onclick = () => { closedByUser = true; clearInterval(waitTimer); location.href = '/'; };
    try {
      const r = await fetch('/api/agents', { headers: { Authorization: 'Bearer ' + token } });
      const list = await r.json();
      const a = Array.isArray(list) ? list.find((x) => x.id === agentId) : null;
      if (a && !a.online) sawOffline = true;
      // 다시 시작은 한 번 꺼졌다가 켜져야 함 (1분 넘게 안 꺼지면 그냥 연결 시도)
      if (a && a.online && (sawOffline || Date.now() - waitStart > 60000)) {
        clearInterval(waitTimer); waitTimer = null;
        reconnectTries = 0;
        busy('다시 연결하는 중');
        setTimeout(connect2, 1500);
      }
    } catch {}
  };
  tick();
  waitTimer = setInterval(tick, 3000);
}
function startRebootWait() {
  toast('원격 컴퓨터를 다시 시작합니다');
  setTimeout(() => waitForAgent('원격 컴퓨터를 다시 시작하는 중', true), 1500);
}


// ---------- 기능 버튼 (원격 컴퓨터 버전에 따라) ----------
function applyCaps() {
  $('#btnFiles').hidden = !caps.includes('file');
  $('#btnReboot').hidden = !caps.includes('reboot');
  $('#btnCad').hidden = !caps.includes('cad');
}
applyCaps();

$('#btnCad').onclick = () => send({ t: 'cad' });
$('#btnReboot').onclick = () => { $('#rebootModal').hidden = false; $('#rbForce').checked = false; };
$('#rbCancel').onclick = () => ($('#rebootModal').hidden = true);
$('#rbOk').onclick = () => {
  $('#rebootModal').hidden = true;
  send({ t: 'reboot', force: $('#rbForce').checked });
};

// ---------- 파일 주고받기 ----------
// 파일은 서버에 저장되지 않고 두 컴퓨터 사이에서 바로 전달됨
const enc8 = new TextEncoder(), dec8 = new TextDecoder();
let fileReq = 0, fileId = 0, curDir = '', sep = '\\';
const transfers = new Map(); // id → {dir:'up'|'down', name, size, done, el, ...}

function fileSend(buf) {
  if (transport === 'p2p' && dcFile && dcFile.readyState === 'open') {
    if (dcFile.bufferedAmount < (4 << 20)) { dcFile.send(buf); return Promise.resolve(); }
    return new Promise((res) => { dcFile.onbufferedamountlow = () => { dcFile.onbufferedamountlow = null; dcFile.send(buf); res(); }; });
  }
  return new Promise((res, rej) => {
    const go = () => {
      if (!ws || ws.readyState !== 1) return rej(new Error('연결 끊김'));
      if (ws.bufferedAmount > (4 << 20)) return setTimeout(go, 20);
      ws.send(buf); res();
    };
    go();
  });
}
function fileCtl(o) {
  const j = enc8.encode(JSON.stringify(o));
  const b = new Uint8Array(1 + j.length);
  b[0] = 20; b.set(j, 1);
  return fileSend(b);
}
const chunkSize = () => (transport === 'p2p' ? 60 << 10 : 512 << 10);

function onFileMsg(buf) {
  const u8 = new Uint8Array(buf);
  if (u8[0] === 20) {
    let m; try { m = JSON.parse(dec8.decode(u8.subarray(1))); } catch { return; }
    handleFileCtl(m);
  } else if (u8[0] === 22) {
    const id = new DataView(buf).getUint32(1, true);
    const t = transfers.get(id);
    if (t) t.onChunk(u8.subarray(5));
  }
}

function handleFileCtl(m) {
  const t = transfers.get(m.id);
  switch (m.t) {
    case 'ls': if (m.req === fileReq) renderList(m); break;
    case 'put-ready': t && t.ready && t.ready(m); break;
    case 'put-ack': if (t) { t.acked = m.n; t.wake && t.wake(); } break;
    case 'put-done': t && t.finish(true, m); break;
    case 'put-err': case 'get-err': t && t.finish(false, m); break;
    case 'get-start': t && t.start(m); break;
    case 'get-end': t && t.end(m); break;
  }
}

// 패널 열기/닫기
$('#btnFiles').onclick = () => toggleFiles();
$('#fpClose').onclick = () => toggleFiles(false);
function toggleFiles(on = $('#filePanel').hidden) {
  $('#filePanel').hidden = !on;
  document.body.classList.toggle('fp-open', on);
  $('#btnFiles').classList.toggle('on', on);
  setTimeout(layout, 50);
  if (on && !$('#fpList').dataset.loaded) ls('');
}
function ls(path) {
  fileReq++;
  $('#fpList').innerHTML = '<div class="fp-empty"><div class="spinner"></div></div>';
  fileCtl({ t: 'ls', req: fileReq, path });
}
const fileIcon = (d) => d
  ? '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/></svg>'
  : '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z"/><path d="M14 3v5h5"/></svg>';
function fmtSize(n) {
  if (n == null) return '';
  if (n >= 1 << 30) return (n / (1 << 30)).toFixed(1) + ' GB';
  if (n >= 1 << 20) return (n / (1 << 20)).toFixed(1) + ' MB';
  if (n >= 1 << 10) return Math.round(n / 1024) + ' KB';
  return n + ' B';
}
function joinPath(dir, name) {
  if (dir.includes('/') && !dir.includes('\\')) sep = '/'; else sep = '\\';
  return dir.endsWith(sep) ? dir + name : dir + sep + name;
}
function renderList(m) {
  $('#fpList').dataset.loaded = '1';
  curDir = m.path || '';
  $('#fpPath').textContent = !curDir ? '내 PC' : curDir.length > 38 ? '…' + curDir.slice(-37) : curDir;
  $('#fpPath').title = curDir;
  $('#fpUp').disabled = !curDir;
  $('#fpUp').onclick = () => ls(m.parent || '');
  $('#fpUpload').disabled = !curDir;
  if (m.places) {
    $('#fpPlaces').innerHTML = m.places.map((p) => `<button data-path="${esc(p.path)}">${esc(p.name)}</button>`).join('')
      + (m.drives || []).map((d) => `<button data-path="${esc(d.n)}">${esc(d.n.replace(/\\$/, ''))}</button>`).join('');
  }
  if (m.error) { $('#fpList').innerHTML = `<div class="fp-empty err">${esc(m.error)}</div>`; return; }
  if (!curDir) {
    $('#fpList').innerHTML = `<div class="fp-empty">위에서 폴더를 고르세요.<br><br>파일을 원격 화면 위로 끌어다 놓으면<br><b>바탕 화면 › SID Remote 받은 파일</b>에 저장됩니다.</div>`;
    return;
  }
  const rows = (m.entries || []).map((e) => `<div class="fp-row ${e.d ? 'dir' : ''}" data-name="${esc(e.n)}" data-dir="${e.d ? 1 : ''}" data-size="${e.s || 0}">
      <span class="fi">${fileIcon(e.d)}</span><span class="fn" title="${esc(e.n)}">${esc(e.n)}</span>
      <span class="fs">${e.d ? '' : fmtSize(e.s)}</span>
      ${e.d ? '' : '<button class="fdl" title="내 컴퓨터로 받기">⬇</button>'}</div>`).join('');
  $('#fpList').innerHTML = rows || '<div class="fp-empty">빈 폴더입니다</div>';
  if (m.truncated) $('#fpList').insertAdjacentHTML('beforeend', '<div class="fp-empty">파일이 너무 많아 일부만 표시합니다</div>');
}
$('#fpPlaces').onclick = (e) => { const b = e.target.closest('[data-path]'); if (b) ls(b.dataset.path); };
$('#fpList').onclick = (e) => {
  const row = e.target.closest('.fp-row');
  if (!row) return;
  const path = joinPath(curDir, row.dataset.name);
  if (row.dataset.dir) ls(path);
  else if (e.target.closest('.fdl')) download(path, row.dataset.name, Number(row.dataset.size));
};
$('#fpList').ondblclick = (e) => {
  const row = e.target.closest('.fp-row');
  if (row && !row.dataset.dir) download(joinPath(curDir, row.dataset.name), row.dataset.name, Number(row.dataset.size));
};
$('#fpRefresh').onclick = () => ls(curDir);
$('#fpUpload').onclick = () => $('#fpInput').click();
$('#fpInput').onchange = (e) => { [...e.target.files].forEach((f) => upload(f, curDir)); e.target.value = ''; };

// 진행 표시
function addTransfer(t) {
  const el = document.createElement('div');
  el.className = 'tr';
  el.innerHTML = `<div class="tr-top"><span class="tr-dir">${t.dir === 'up' ? '⬆' : '⬇'}</span><span class="tr-name" title="${esc(t.name)}">${esc(t.name)}</span>
    <button class="tr-x" title="취소">✕</button></div><div class="pbar"><div class="pfill"></div></div><div class="tr-info">준비 중</div>`;
  el.querySelector('.tr-x').onclick = () => { if (!t.done) { fileCtl({ t: 'cancel', id: t.id }); t.finish(false, { error: '취소했습니다' }); } else el.remove(); };
  $('#fpTransfers').prepend(el);
  $('#fpTransfers').hidden = false;
  t.el = el;
  t.t0 = performance.now();
  transfers.set(t.id, t);
  if ($('#filePanel').hidden) toggleFiles(true);
}
function progress(t, n) {
  const pct = t.size ? Math.min(100, (n / t.size) * 100) : 0;
  t.el.querySelector('.pfill').style.width = pct.toFixed(1) + '%';
  const sec = (performance.now() - t.t0) / 1000;
  const speed = sec > 0.3 ? fmtSize(n / sec) + '/s' : '';
  t.el.querySelector('.tr-info').textContent = `${fmtSize(n)} / ${fmtSize(t.size)} · ${Math.round(pct)}%${speed ? ' · ' + speed : ''}`;
}
function finishUI(t, ok, text) {
  t.done = true;
  t.el.classList.add(ok ? 'ok' : 'bad');
  t.el.querySelector('.tr-info').textContent = text;
  t.el.querySelector('.tr-x').title = '목록에서 지우기';
  if (ok) t.el.querySelector('.pfill').style.width = '100%';
  transfers.delete(t.id);
}
function failAllTransfers(msg) {
  for (const t of [...transfers.values()]) t.finish(false, { error: msg });
}

// 올리기: 내 컴퓨터 → 원격 컴퓨터
const upQueue = [];
let uploading = false;
function upload(file, dir) {
  upQueue.push({ file, dir });
  if (!uploading) nextUpload();
}
async function nextUpload() {
  const job = upQueue.shift();
  if (!job) { uploading = false; return; }
  uploading = true;
  const { file, dir } = job;
  const t = { id: ++fileId, dir: 'up', name: file.name, size: file.size, acked: 0 };
  let finished;
  const done = new Promise((r) => (finished = r));
  t.finish = (ok, m) => {
    if (t.done) return;
    finishUI(t, ok, ok ? '보냄 → ' + (m.path || '') : (m.error || '실패'));
    if (ok) { toast(`'${file.name}' 보냄`); if (dir && dir === curDir) ls(curDir); }
    t.wake && t.wake();
    finished();
  };
  addTransfer(t);
  const readyP = new Promise((r) => (t.ready = r));
  await fileCtl({ t: 'put', id: t.id, name: file.name, size: file.size, dir: dir || '' });
  const rm = await Promise.race([readyP, done]);
  if (!t.done) {
    try {
      const cs = chunkSize();
      let off = 0;
      while (off < file.size && !t.done) {
        // 받는 쪽이 따라올 때까지 (최대 8MB 앞서 보냄)
        while (off - t.acked > (8 << 20) && !t.done) await new Promise((r) => { t.wake = r; setTimeout(r, 2000); });
        const data = new Uint8Array(await file.slice(off, off + cs).arrayBuffer());
        const b = new Uint8Array(5 + data.length);
        b[0] = 21; new DataView(b.buffer).setUint32(1, t.id, true); b.set(data, 5);
        await fileSend(b);
        off += data.length;
        progress(t, off);
      }
      if (!t.done) {
        await fileCtl({ t: 'put-end', id: t.id });
        t.el.querySelector('.tr-info').textContent = '저장 중...';
      }
    } catch (err) { t.finish(false, { error: err.message }); }
  }
  await done;
  nextUpload();
}

// 받기: 원격 컴퓨터 → 내 컴퓨터
async function download(path, name, size) {
  let writer = null;
  // 크롬·엣지: 저장 위치를 먼저 고르고 바로 디스크에 씀 (큰 파일도 메모리 걱정 없음)
  if (window.showSaveFilePicker) {
    try {
      const h = await window.showSaveFilePicker({ suggestedName: name });
      writer = await h.createWritable();
    } catch (e) {
      if (e.name === 'AbortError') return;
      writer = null;
    }
  } else if (size > 1.5 * (1 << 30)) {
    toast('1.5GB 넘는 파일은 크롬이나 엣지에서 받아 주세요'); return;
  }
  const t = { id: ++fileId, dir: 'down', name, size, received: 0, lastAck: 0, parts: [] };
  let chain = Promise.resolve();
  t.start = (m) => { t.size = m.size; progress(t, 0); };
  t.onChunk = (data) => {
    const copy = data.slice();
    t.received += copy.length;
    if (writer) chain = chain.then(() => writer.write(copy)); else t.parts.push(copy);
    if (t.received - t.lastAck >= (1 << 20)) { t.lastAck = t.received; fileCtl({ t: 'get-ack', id: t.id, n: t.received }); }
    progress(t, t.received);
  };
  t.end = async () => {
    await chain;
    if (writer) await writer.close();
    else {
      const a = document.createElement('a');
      a.href = URL.createObjectURL(new Blob(t.parts));
      a.download = name;
      a.click();
      setTimeout(() => URL.revokeObjectURL(a.href), 60000);
    }
    t.parts = [];
    finishUI(t, true, `받음 · ${fmtSize(t.received)}`);
    toast(`'${name}' 받음`);
  };
  t.finish = (ok, m) => {
    if (t.done) return;
    if (writer) writer.abort().catch(() => {});
    t.parts = [];
    finishUI(t, ok, m.error || '실패');
  };
  addTransfer(t);
  fileCtl({ t: 'get', id: t.id, path });
}

// 원격 화면 위로 끌어다 놓기
const stageEl = $('#stage');
let dragN = 0;
stageEl.addEventListener('dragenter', (e) => { if (!caps.includes('file') || !live()) return; e.preventDefault(); dragN++; $('#dropHint').hidden = false; });
stageEl.addEventListener('dragover', (e) => { if (caps.includes('file') && live()) e.preventDefault(); });
stageEl.addEventListener('dragleave', () => { if (--dragN <= 0) { dragN = 0; $('#dropHint').hidden = true; } });
stageEl.addEventListener('drop', (e) => {
  e.preventDefault(); dragN = 0; $('#dropHint').hidden = true;
  if (!caps.includes('file') || !live()) return;
  const files = [...(e.dataTransfer.files || [])];
  // 파일 창에서 폴더를 열어 두었으면 그 폴더로, 아니면 바탕 화면 › SID Remote 받은 파일
  const dir = !$('#filePanel').hidden && curDir ? curDir : '';
  files.forEach((f) => upload(f, dir));
});

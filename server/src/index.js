// SID Remote 중계 서버 (Cloudflare Worker + Durable Object)
// - 관리자 로그인 / 계정 관리
// - 원격 컴퓨터(에이전트) 등록·승인·목록
// - 브라우저 ↔ 에이전트 연결 신호 교환 (WebRTC) 및 P2P 실패 시 화면 중계

import { DurableObject } from 'cloudflare:workers';

export default {
  async fetch(request, env) {
    const url = new URL(request.url);
    // 설정 점검용 (값은 노출하지 않고 있는지 여부만)
    if (url.pathname === '/api/health') {
      const hub = env.HUB.get(env.HUB.idFromName('hub'));
      let inHub = null;
      try { inHub = await (await hub.fetch(new Request(new URL('/api/_health', url)))).json(); } catch (e) { inHub = String(e); }
      return json({ worker: { turnKeyId: !!env.TURN_KEY_ID, turnToken: !!env.TURN_KEY_API_TOKEN }, hub: inHub });
    }
    if (url.pathname.startsWith('/api/') || url.pathname.startsWith('/ws/')) {
      const hub = env.HUB.get(env.HUB.idFromName('hub'));
      return hub.fetch(request);
    }
    return env.ASSETS.fetch(request);
  },
};

const TOKEN_TTL = 12 * 60 * 60 * 1000; // 12시간

// 서버가 받아 주는 가장 오래된 원격 컴퓨터 프로그램 (주고받는 방식이 바뀌면 올림)
// 이보다 오래된 PC 는 목록에 '업데이트 필요'로 표시되고 원격 접속이 막히며, 업데이트 버튼만 동작
const MIN_AGENT_PROTO = 1;
const MIN_AGENT_VERSION = 'v1.0.0';
const enc = new TextEncoder();
const dec = new TextDecoder();

function json(data, status = 200) {
  return new Response(JSON.stringify(data), {
    status,
    headers: { 'Content-Type': 'application/json; charset=utf-8', 'Cache-Control': 'no-store' },
  });
}

function b64url(buf) {
  let s = btoa(String.fromCharCode(...new Uint8Array(buf)));
  return s.replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}
function fromB64url(s) {
  s = s.replace(/-/g, '+').replace(/_/g, '/');
  const bin = atob(s);
  return Uint8Array.from(bin, (c) => c.charCodeAt(0));
}
function randId(bytes = 16) {
  return b64url(crypto.getRandomValues(new Uint8Array(bytes)));
}
function hex(buf) {
  return [...new Uint8Array(buf)].map((b) => b.toString(16).padStart(2, '0')).join('');
}
async function sha256(s) {
  return hex(await crypto.subtle.digest('SHA-256', enc.encode(s)));
}
async function pbkdf2(password, saltB64) {
  const key = await crypto.subtle.importKey('raw', enc.encode(password), 'PBKDF2', false, ['deriveBits']);
  const bits = await crypto.subtle.deriveBits(
    { name: 'PBKDF2', hash: 'SHA-256', salt: fromB64url(saltB64), iterations: 100000 },
    key,
    256
  );
  return b64url(bits);
}
// 아이디는 대소문자·앞뒤 공백 무시
function findUser(admins, name) {
  const n = String(name || '').trim().toLowerCase();
  return Object.keys(admins).find((k) => k.toLowerCase() === n) || n;
}

function safeEqual(a, b) {
  if (a.length !== b.length) return false;
  let r = 0;
  for (let i = 0; i < a.length; i++) r |= a.charCodeAt(i) ^ b.charCodeAt(i);
  return r === 0;
}

export class Hub extends DurableObject {
  constructor(ctx, env) {
    super(ctx, env);
    this.loginFails = new Map(); // ip → {n, until}
    this.recentViewers = new Map(); // sid → {user, ip} (접속 종료 직후 기록용)
    // 에이전트 keepalive 는 DO 를 깨우지 않고 자동 응답
    ctx.setWebSocketAutoResponse(new WebSocketRequestResponsePair('ping', 'pong'));
    this.sql = ctx.storage.sql;
    this.sql.exec(`CREATE TABLE IF NOT EXISTS audit (
      id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, user TEXT, action TEXT NOT NULL,
      agent TEXT, agent_name TEXT, detail TEXT, ip TEXT)`);
    this.sql.exec('CREATE INDEX IF NOT EXISTS audit_ts ON audit(ts)');
    ctx.blockConcurrencyWhile(async () => {
      this.secret = await ctx.storage.get('secret');
      if (!this.secret) {
        this.secret = randId(32);
        await ctx.storage.put('secret', this.secret);
      }
      const admins = await ctx.storage.get('admins');
      if (!admins || Object.keys(admins).length === 0) {
        const salt = randId(16);
        await ctx.storage.put('admins', {
          admin: { salt, hash: await pbkdf2('1111', salt), created: Date.now(), isDefault: true },
        });
      }
    });
  }

  // ---------- 토큰 ----------
  async hmac(data) {
    const key = await crypto.subtle.importKey('raw', enc.encode(this.secret), { name: 'HMAC', hash: 'SHA-256' }, false, ['sign']);
    return b64url(await crypto.subtle.sign('HMAC', key, enc.encode(data)));
  }
  async makeToken(user, ver) {
    const body = b64url(enc.encode(JSON.stringify({ u: user, v: ver, exp: Date.now() + TOKEN_TTL })));
    return body + '.' + (await this.hmac(body));
  }
  async verifyToken(token) {
    if (!token || !token.includes('.')) return null;
    const [body, sig] = token.split('.');
    if (!safeEqual(sig, await this.hmac(body))) return null;
    let p;
    try {
      p = JSON.parse(dec.decode(fromB64url(body)));
    } catch {
      return null;
    }
    if (p.exp < Date.now()) return null;
    const admins = (await this.ctx.storage.get('admins')) || {};
    const a = admins[p.u];
    // 비밀번호 변경·계정 삭제 시 기존 토큰 무효화
    if (!a || (a.tokenVer || 0) !== p.v) return null;
    return p.u;
  }
  async authUser(request) {
    const h = request.headers.get('Authorization') || '';
    const t = h.startsWith('Bearer ') ? h.slice(7) : new URL(request.url).searchParams.get('token');
    return this.verifyToken(t);
  }

  // ---------- STUN/TURN 서버 ----------
  // Cloudflare TURN 키가 설정돼 있으면 짧게 쓰는 TURN 인증 정보를 발급 (12시간 동안 재사용)
  // → 회사 방화벽 등으로 직접 연결이 안 될 때도 UDP 중계로 빠르게 연결
  async iceServers() {
    const stun = [{ urls: ['stun:stun.cloudflare.com:3478', 'stun:stun.l.google.com:19302'] }];
    const keyId = this.env.TURN_KEY_ID, token = this.env.TURN_KEY_API_TOKEN;
    if (!keyId || !token) return { iceServers: stun, turn: false, why: !keyId && !token ? 'TURN 키 2개가 모두 없음' : !keyId ? 'TURN_KEY_ID 없음' : 'TURN_KEY_API_TOKEN 없음' };
    if (this.iceCache && this.iceCache.exp > Date.now()) return this.iceCache.value;
    try {
      const r = await fetch(`https://rtc.live.cloudflare.com/v1/turn/keys/${keyId}/credentials/generate-ice-servers`, {
        method: 'POST',
        headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
        body: JSON.stringify({ ttl: 86400 }),
      });
      if (!r.ok) throw new Error('Cloudflare 가 TURN 발급 거절 (' + r.status + (r.status === 401 || r.status === 403 ? ' · API Token 이 틀림' : r.status === 404 ? ' · TURN_KEY_ID 가 틀림' : '') + ')');
      const d = await r.json();
      // 브라우저가 막는 53번 포트 주소는 빼서 연결 대기 시간을 줄임
      const servers = (d.iceServers || []).map((sv) => ({
        ...sv,
        urls: (Array.isArray(sv.urls) ? sv.urls : [sv.urls]).filter((u) => !/:53(\?|$)/.test(u)),
      })).filter((sv) => sv.urls.length);
      const value = { iceServers: servers.length ? servers : stun, turn: servers.length > 0 };
      this.iceCache = { value, exp: Date.now() + 12 * 3600 * 1000 };
      return value;
    } catch (e) {
      console.log('TURN 발급 실패', e);
      return { iceServers: stun, turn: false, why: String(e && e.message || e) };
    }
  }

  // ---------- 접속 기록 (감사 로그) ----------
  async audit({ user = '', action, agent = '', detail = '', ip = '' }) {
    try {
      let agentName = '';
      if (agent) agentName = (await this.getAgents())[agent]?.name || '';
      this.sql.exec('INSERT INTO audit (ts, user, action, agent, agent_name, detail, ip) VALUES (?, ?, ?, ?, ?, ?, ?)',
        Date.now(), String(user).slice(0, 64), action, agent, agentName, String(detail).slice(0, 500), ip);
      // 1년 지난 기록은 정리
      if (Math.random() < 0.01) this.sql.exec('DELETE FROM audit WHERE ts < ?', Date.now() - 365 * 86400 * 1000);
    } catch (e) {
      console.log('audit error', e);
    }
  }

  listAudit(url) {
    const q = url.searchParams;
    const limit = Math.min(Math.max(parseInt(q.get('limit')) || 100, 1), 5000);
    const where = [], args = [];
    if (q.get('before')) { where.push('id < ?'); args.push(parseInt(q.get('before'))); }
    if (q.get('from')) { where.push('ts >= ?'); args.push(parseInt(q.get('from'))); }
    if (q.get('agent')) { where.push('agent = ?'); args.push(q.get('agent')); }
    if (q.get('user')) { where.push('user = ?'); args.push(q.get('user')); }
    if (q.get('action')) {
      const acts = q.get('action').split(',');
      where.push(`action IN (${acts.map(() => '?').join(',')})`); args.push(...acts);
    }
    const w = where.length ? 'WHERE ' + where.join(' AND ') : '';
    if (q.get('paged')) { // 페이지 단위: { rows, total }
      const offset = Math.max(parseInt(q.get('offset')) || 0, 0);
      const total = this.sql.exec(`SELECT COUNT(*) AS n FROM audit ${w}`, ...args).one().n;
      const rows = this.sql.exec(`SELECT * FROM audit ${w} ORDER BY id DESC LIMIT ? OFFSET ?`, ...args, limit, offset).toArray();
      return json({ rows, total });
    }
    return json(this.sql.exec(`SELECT * FROM audit ${w} ORDER BY id DESC LIMIT ?`, ...args, limit).toArray());
  }

  // ---------- 상태 ----------
  async getAgents() {
    return (await this.ctx.storage.get('agents')) || {};
  }
  agentSocket(id) {
    return this.ctx.getWebSockets('agent:' + id)[0];
  }
  viewerSockets(agentId) {
    return this.ctx.getWebSockets('va:' + agentId);
  }

  // 비상 복구: Cloudflare 설정에 ADMIN_RESET_PASSWORD 를 넣으면 admin 비밀번호가 그 값으로 바뀜 (값마다 한 번만 적용)
  async applyEmergencyReset() {
    const pw = this.env.ADMIN_RESET_PASSWORD;
    if (!pw) return;
    const marker = await sha256('reset:' + pw);
    if ((await this.ctx.storage.get('resetMarker')) === marker) return;
    const admins = (await this.ctx.storage.get('admins')) || {};
    const a = admins.admin || { created: Date.now() };
    a.salt = randId(16);
    a.hash = await pbkdf2(pw, a.salt);
    a.isDefault = pw === '1111';
    a.tokenVer = (a.tokenVer || 0) + 1;
    admins.admin = a;
    await this.ctx.storage.put('admins', admins);
    await this.ctx.storage.put('resetMarker', marker);
    this.loginFails.clear();
  }

  async fetch(request) {
    const url = new URL(request.url);
    const p = url.pathname;
    try {
      await this.applyEmergencyReset();
      if (p === '/ws/agent') return this.agentConnect(request, url);
      if (p === '/ws/viewer') return this.viewerConnect(request, url);
      if (p === '/api/login' && request.method === 'POST') return this.login(request);
      if (p === '/api/_health') return json({ turnKeyId: !!this.env.TURN_KEY_ID, turnToken: !!this.env.TURN_KEY_API_TOKEN });

      const user = await this.authUser(request);
      if (!user) return json({ error: '로그인이 필요합니다.' }, 401);

      if (p === '/api/me') {
        const admins = await this.ctx.storage.get('admins');
        return json({ username: user, isDefault: !!admins[user]?.isDefault });
      }
      if (p === '/api/agents' && request.method === 'GET') return this.listAgents();
      if (p === '/api/audit' && request.method === 'GET') return this.listAudit(url);
      if (p === '/api/ice' && request.method === 'GET') return json(await this.iceServers());
      this.reqUser = user;
      this.reqIp = request.headers.get('CF-Connecting-IP') || '';
      let m = p.match(/^\/api\/agents\/([A-Za-z0-9_-]{4,64})\/update$/);
      if (m && request.method === 'POST') return this.requestUpdate(m[1]);
      m = p.match(/^\/api\/agents\/([A-Za-z0-9_-]{4,64})\/log$/);
      if (m && request.method === 'GET') return this.fetchLog(m[1]);
      m = p.match(/^\/api\/agents\/([A-Za-z0-9_-]{4,64})$/);
      if (m && request.method === 'POST') return this.updateAgent(m[1], await request.json());
      if (m && request.method === 'DELETE') return this.deleteAgent(m[1]);
      if (p === '/api/admins' && request.method === 'GET') return this.listAdmins();
      if (p === '/api/admins' && request.method === 'POST') return this.addAdmin(await request.json());
      m = p.match(/^\/api\/admins\/([^/]+)\/password$/);
      if (m && request.method === 'POST') return this.resetPassword(user, decodeURIComponent(m[1]), await request.json());
      m = p.match(/^\/api\/admins\/(.+)$/);
      if (m && request.method === 'DELETE') return this.deleteAdmin(user, decodeURIComponent(m[1]));
      if (p === '/api/password' && request.method === 'POST') return this.changePassword(user, await request.json());
      return json({ error: 'not found' }, 404);
    } catch (e) {
      return json({ error: String(e?.message || e) }, 500);
    }
  }

  // ---------- 관리자 ----------
  async login(request) {
    const ip = request.headers.get('CF-Connecting-IP') || 'local';
    const f = this.loginFails.get(ip);
    if (f && f.until > Date.now()) {
      return json({ error: '로그인 시도가 너무 많습니다. 잠시 후 다시 시도하세요.' }, 429);
    }
    let { username = '', password = '' } = await request.json();
    const admins = (await this.ctx.storage.get('admins')) || {};
    username = findUser(admins, username);
    const a = admins[username];
    if (!a || !safeEqual(await pbkdf2(password, a.salt), a.hash)) {
      const n = (f?.n || 0) + 1;
      this.loginFails.set(ip, { n: n >= 10 ? 0 : n, until: n >= 10 ? Date.now() + 10 * 60 * 1000 : 0 });
      await this.audit({ user: username, action: 'login-fail', ip, detail: a ? '비밀번호 틀림' : '없는 아이디' });
      return json({ error: '아이디 또는 비밀번호가 올바르지 않습니다.' }, 401);
    }
    this.loginFails.delete(ip);
    await this.audit({ user: username, action: 'login', ip });
    return json({ token: await this.makeToken(username, a.tokenVer || 0), username, isDefault: !!a.isDefault });
  }

  async listAdmins() {
    const admins = (await this.ctx.storage.get('admins')) || {};
    return json(Object.entries(admins).map(([u, a]) => ({ username: u, created: a.created })));
  }

  async addAdmin({ username = '', password = '' }) {
    username = String(username).trim().toLowerCase();
    if (!/^[a-z0-9._@-]{3,32}$/.test(username)) return json({ error: '아이디는 영문/숫자 3~32자로 입력하세요.' }, 400);
    if (String(password).length < 4) return json({ error: '비밀번호는 4자 이상이어야 합니다.' }, 400);
    const admins = (await this.ctx.storage.get('admins')) || {};
    if (admins[findUser(admins, username)]) return json({ error: '이미 있는 아이디입니다.' }, 400);
    const salt = randId(16);
    admins[username] = { salt, hash: await pbkdf2(password, salt), created: Date.now() };
    await this.ctx.storage.put('admins', admins);
    await this.audit({ user: this.reqUser, action: 'admin-add', detail: username, ip: this.reqIp });
    return json({ ok: true });
  }

  async deleteAdmin(me, username) {
    const admins = (await this.ctx.storage.get('admins')) || {};
    username = findUser(admins, username);
    if (username === me) return json({ error: '현재 로그인한 계정은 삭제할 수 없습니다.' }, 400);
    if (!admins[username]) return json({ error: '없는 계정입니다.' }, 404);
    delete admins[username];
    await this.ctx.storage.put('admins', admins);
    await this.audit({ user: me, action: 'admin-delete', detail: username, ip: this.reqIp });
    return json({ ok: true });
  }

  async changePassword(user, { current = '', next = '' }) {
    const admins = (await this.ctx.storage.get('admins')) || {};
    const a = admins[user];
    if (!safeEqual(await pbkdf2(current, a.salt), a.hash)) return json({ error: '현재 비밀번호가 올바르지 않습니다.' }, 400);
    if (String(next).length < 4) return json({ error: '새 비밀번호는 4자 이상이어야 합니다.' }, 400);
    a.salt = randId(16);
    a.hash = await pbkdf2(next, a.salt);
    a.isDefault = false;
    a.tokenVer = (a.tokenVer || 0) + 1;
    await this.ctx.storage.put('admins', admins);
    await this.audit({ user, action: 'password', detail: '내 비밀번호 변경', ip: this.reqIp });
    return json({ ok: true, token: await this.makeToken(user, a.tokenVer) });
  }

  // 로그인한 관리자가 다른(또는 자기) 계정 비밀번호를 새로 지정
  async resetPassword(me, username, { password = '' }) {
    const admins = (await this.ctx.storage.get('admins')) || {};
    username = findUser(admins, username);
    const a = admins[username];
    if (!a) return json({ error: '없는 계정입니다.' }, 404);
    if (String(password).length < 4) return json({ error: '비밀번호는 4자 이상이어야 합니다.' }, 400);
    a.salt = randId(16);
    a.hash = await pbkdf2(password, a.salt);
    a.isDefault = username === 'admin' && password === '1111';
    a.tokenVer = (a.tokenVer || 0) + 1; // 그 계정의 기존 로그인 해제
    await this.ctx.storage.put('admins', admins);
    await this.audit({ user: me, action: 'password', detail: `'${username}' 비밀번호 재설정`, ip: this.reqIp });
    const out = { ok: true, isDefault: a.isDefault };
    if (username === me) out.token = await this.makeToken(me, a.tokenVer);
    return json(out);
  }

  // ---------- 원격 컴퓨터 ----------
  async listAgents() {
    const agents = await this.getAgents();
    const list = Object.values(agents).map((a) => {
      const ws = this.agentSocket(a.id);
      const att = ws ? ws.deserializeAttachment() : null;
      const upd = att?.update;
      const live = Object.values(att?.live || {}).filter((x) => Date.now() - x.at < 15000);
      return {
      id: a.id,
      name: a.name,
      approved: a.approved,
      version: a.version,
      os: a.os,
      lastSeen: a.lastSeen,
      created: a.created,
      ip: a.ip,
      online: !!ws,
      viewers: this.viewerSockets(a.id).length,
      mode: a.mode || 'user',
      updateRequired: (a.proto || 1) < MIN_AGENT_PROTO,
      minVersion: MIN_AGENT_VERSION,
      // 최근 10분 안의 업데이트 진행 상태
      update: upd && Date.now() - upd.at < 10 * 60 * 1000 ? upd : null,
      live,
      lastStats: a.lastStats || null,
    };
    });
    list.sort((x, y) => (y.online - x.online) || (x.approved === y.approved ? x.name.localeCompare(y.name) : x.approved ? 1 : -1));
    return json(list);
  }

  async updateAgent(id, body) {
    const agents = await this.getAgents();
    const a = agents[id];
    if (!a) return json({ error: '없는 컴퓨터입니다.' }, 404);
    if (typeof body.name === 'string' && body.name.trim()) a.name = body.name.trim().slice(0, 40);
    if (typeof body.approved === 'boolean') a.approved = body.approved;
    if (body.name) a.customName = true;
    await this.ctx.storage.put('agents', agents);
    if (body.approved === true) await this.audit({ user: this.reqUser, action: 'agent-approve', agent: id, ip: this.reqIp });
    if (typeof body.name === 'string') await this.audit({ user: this.reqUser, action: 'agent-rename', agent: id, detail: a.name, ip: this.reqIp });
    const ws = this.agentSocket(id);
    if (ws) ws.send(JSON.stringify({ t: 'status', approved: a.approved, updateRequired: (a.proto || 1) < MIN_AGENT_PROTO, minVersion: MIN_AGENT_VERSION }));
    return json({ ok: true });
  }

  async requestUpdate(id) {
    const ws = this.agentSocket(id);
    if (!ws) return json({ error: '컴퓨터가 오프라인입니다.' }, 409);
    if (this.viewerSockets(id).length) return json({ error: '원격 제어 중인 컴퓨터는 업데이트할 수 없습니다. 연결을 끊은 뒤 다시 시도하세요.' }, 409);
    const att = ws.deserializeAttachment();
    att.update = { phase: 'checking', message: '업데이트 요청됨', at: Date.now() };
    ws.serializeAttachment(att);
    ws.send(JSON.stringify({ t: 'do-update' }));
    await this.audit({ user: this.reqUser, action: 'agent-update', agent: id, ip: this.reqIp });
    return json({ ok: true });
  }

  // 원격 PC 의 프로그램 기록(agent.log 끝부분)을 받아 옴. 서버에는 저장하지 않고 바로 전달
  async fetchLog(id) {
    const ws = this.agentSocket(id);
    if (!ws) return json({ error: '컴퓨터가 오프라인입니다.' }, 409);
    const rid = crypto.randomUUID();
    this.logWaiters ??= new Map();
    const text = await new Promise((resolve) => {
      const timer = setTimeout(() => { this.logWaiters.delete(rid); resolve(null); }, 10000);
      this.logWaiters.set(rid, (t) => { clearTimeout(timer); this.logWaiters.delete(rid); resolve(t); });
      ws.send(JSON.stringify({ t: 'get-log', rid }));
    });
    if (text === null) return json({ error: '응답이 없습니다. 이 컴퓨터의 SID Remote 를 v1.3.6 이상으로 업데이트해 주세요.' }, 504);
    await this.audit({ user: this.reqUser, action: 'agent-log', agent: id, ip: this.reqIp });
    return new Response(text, { headers: { 'Content-Type': 'text/plain; charset=utf-8', 'Cache-Control': 'no-store' } });
  }

  async deleteAgent(id) {
    await this.audit({ user: this.reqUser, action: 'agent-delete', agent: id, ip: this.reqIp });
    const agents = await this.getAgents();
    delete agents[id];
    await this.ctx.storage.put('agents', agents);
    const ws = this.agentSocket(id);
    if (ws) ws.close(4003, 'deleted');
    return json({ ok: true });
  }

  // ---------- WebSocket: 에이전트 ----------
  async agentConnect(request, url) {
    if (request.headers.get('Upgrade') !== 'websocket') return new Response('expected websocket', { status: 426 });
    const id = url.searchParams.get('id') || '';
    const secret = url.searchParams.get('secret') || '';
    if (!/^[A-Za-z0-9_-]{4,64}$/.test(id) || secret.length < 16) return new Response('bad request', { status: 400 });

    const agents = await this.getAgents();
    const secretHash = await sha256(secret);
    let a = agents[id];
    if (a && !safeEqual(a.secretHash, secretHash)) return new Response('forbidden', { status: 403 });
    const isNew = !a;
    if (!a) {
      a = agents[id] = { id, secretHash, approved: false, created: Date.now() };
    }
    a.mode = (url.searchParams.get('mode') || 'user').slice(0, 10);
    a.proto = parseInt(url.searchParams.get('proto')) || 1; // v1.0.x 는 값이 없음 → 1
    if (!a.customName) a.name = (url.searchParams.get('name') || id).slice(0, 40);
    a.version = (url.searchParams.get('version') || '').slice(0, 20);
    a.os = (url.searchParams.get('os') || '').slice(0, 20);
    a.ip = request.headers.get('CF-Connecting-IP') || '';
    a.lastSeen = Date.now();
    await this.ctx.storage.put('agents', agents);
    if (isNew) await this.audit({ action: 'agent-register', agent: id, detail: '새 컴퓨터 설치됨', ip: a.ip });

    // 같은 ID 의 이전 연결 정리
    for (const old of this.ctx.getWebSockets('agent:' + id)) old.close(4000, 'replaced');

    const pair = new WebSocketPair();
    this.ctx.acceptWebSocket(pair[1], ['agent:' + id]);
    pair[1].serializeAttachment({ kind: 'agent', id });
    pair[1].send(JSON.stringify({ t: 'status', approved: a.approved, updateRequired: a.proto < MIN_AGENT_PROTO, minVersion: MIN_AGENT_VERSION }));
    // 연결 중인 뷰어가 있었다면 다시 연결 알림
    for (const v of this.viewerSockets(id)) {
      const att = v.deserializeAttachment();
      pair[1].send(JSON.stringify({ t: 'open', sid: att.sid, user: att.user }));
    }
    return new Response(null, { status: 101, webSocket: pair[0] });
  }

  // ---------- WebSocket: 브라우저(뷰어) ----------
  async viewerConnect(request, url) {
    if (request.headers.get('Upgrade') !== 'websocket') return new Response('expected websocket', { status: 426 });
    const user = await this.verifyToken(url.searchParams.get('token'));
    if (!user) return new Response('unauthorized', { status: 401 });
    const agentId = url.searchParams.get('agent') || '';
    const agents = await this.getAgents();
    const a = agents[agentId];

    const pair = new WebSocketPair();
    const ws = pair[1];
    const sid = randId(9);
    this.ctx.acceptWebSocket(ws, ['va:' + agentId, 'viewer:' + sid]);
    ws.serializeAttachment({ kind: 'viewer', sid, agentId, user, ip: request.headers.get('CF-Connecting-IP') || '' });

    const agentWs = this.agentSocket(agentId);
    if (!a) ws.send(JSON.stringify({ t: 'error', error: '등록되지 않은 컴퓨터입니다.' }));
    else if (!a.approved) ws.send(JSON.stringify({ t: 'error', error: '아직 승인되지 않은 컴퓨터입니다. 관리 화면에서 승인해 주세요.' }));
    else if (!agentWs) ws.send(JSON.stringify({ t: 'error', error: '컴퓨터가 꺼져 있거나 오프라인입니다.' }));
    else if ((a.proto || 1) < MIN_AGENT_PROTO)
      ws.send(JSON.stringify({ t: 'error', code: 'update-required', error: `이 컴퓨터의 SID Remote(${a.version || '이전 버전'})가 오래되어 접속할 수 없습니다. 관리 페이지 목록에서 [업데이트]를 누르거나, 그 컴퓨터의 트레이 아이콘에서 업데이트해 주세요. (${MIN_AGENT_VERSION} 이상 필요)` }));
    else {
      ws.send(JSON.stringify({ t: 'ready', sid, name: a.name }));
      agentWs.send(JSON.stringify({ t: 'open', sid, user }));
    }
    return new Response(null, { status: 101, webSocket: pair[0] });
  }

  async webSocketMessage(ws, message) {
    const att = ws.deserializeAttachment();
    if (!att) return;
    if (att.kind === 'agent') {
      if (typeof message === 'string') {
        let m;
        try {
          m = JSON.parse(message);
        } catch {
          return;
        }
        if (m.t === 'log') {
          const done = this.logWaiters?.get(String(m.rid || ''));
          if (done) done(String(m.text || ''));
          return;
        }
        if (m.t === 'update') {
          // 업데이트 진행 상황을 연결 정보에 기록 (관리 웹페이지에 실시간 표시)
          att.update = {
            phase: String(m.phase || ''), version: String(m.version || '').slice(0, 20),
            received: Number(m.received) || 0, total: Number(m.total) || 0,
            message: String(m.message || '').slice(0, 200), at: Date.now(),
          };
          ws.serializeAttachment(att);
          return;
        }
        if (!m.sid) return;
        if (m.t === 'live' || m.t === 'bye') {
          // 지금 접속 상태 (관리 페이지 카드 표시용)
          att.live = att.live || {};
          if (m.t === 'live') {
            att.live[m.sid] = { transport: String(m.transport || '').slice(0, 10), codec: String(m.codec || '').slice(0, 30), fps: Math.round(Number(m.fps) || 0), at: Date.now() };
          } else delete att.live[m.sid];
          ws.serializeAttachment(att);
          if (m.t === 'live') return;
        }
        const v = this.ctx.getWebSockets('viewer:' + m.sid)[0];
        const va = v ? v.deserializeAttachment() : this.recentViewers.get(m.sid) || null;
        if (m.t === 'audit') {
          await this.audit({ user: va?.user || '', action: String(m.action || '').slice(0, 30), agent: att.id, detail: m.detail, ip: va?.ip || '' });
          if (m.action === 'session-stats') {
            // 카드에 '최근 접속 품질'로 표시
            const agents = await this.getAgents();
            if (agents[att.id]) {
              agents[att.id].lastStats = { detail: String(m.detail || '').slice(0, 200), at: Date.now() };
              await this.ctx.storage.put('agents', agents);
            }
          }
          return;
        }
        if (m.t === 'auth' && v && va) {
          if (m.ok && !va.authedAt) {
            va.authedAt = Date.now();
            v.serializeAttachment(va);
            await this.audit({ user: va.user, action: 'session-start', agent: att.id, ip: va.ip });
          }
        }
        if (v) v.send(message);
      } else {
        // [sid 길이][sid][payload] → 뷰어에게 payload 만 전달
        const b = new Uint8Array(message);
        const n = b[0];
        const sid = dec.decode(b.subarray(1, 1 + n));
        const v = this.ctx.getWebSockets('viewer:' + sid)[0];
        if (v) v.send(b.subarray(1 + n));
      }
      return;
    }
    if (att.kind === 'viewer') {
      if (typeof message !== 'string') {
        const agentWs = this.agentSocket(att.agentId);
        if (!agentWs) return;
        const sid = enc.encode(att.sid);
        const payload = new Uint8Array(message);
        const out = new Uint8Array(1 + sid.length + payload.length);
        out[0] = sid.length;
        out.set(sid, 1);
        out.set(payload, 1 + sid.length);
        agentWs.send(out);
        return;
      }
      if (message.length > 1_000_000) return;
      let m;
      try {
        m = JSON.parse(message);
      } catch {
        return;
      }
      m.sid = att.sid;
      const agentWs = this.agentSocket(att.agentId);
      if (agentWs) agentWs.send(JSON.stringify(m));
      else ws.send(JSON.stringify({ t: 'error', error: '원격 컴퓨터와 연결이 끊어졌습니다.' }));
    }
  }

  async webSocketClose(ws, code) {
    const att = ws.deserializeAttachment();
    if (!att) return;
    if (att.kind === 'viewer') {
      this.recentViewers.set(att.sid, { user: att.user, ip: att.ip });
      setTimeout(() => this.recentViewers.delete(att.sid), 60000);
      const agentWs = this.agentSocket(att.agentId);
      if (agentWs) agentWs.send(JSON.stringify({ t: 'close', sid: att.sid }));
      if (att.authedAt) {
        const min = Math.round((Date.now() - att.authedAt) / 60000);
        await this.audit({ user: att.user, action: 'session-end', agent: att.agentId, ip: att.ip,
          detail: min < 1 ? '1분 미만' : min < 60 ? `${min}분` : `${Math.floor(min / 60)}시간 ${min % 60}분` });
      }
    } else if (att.kind === 'agent') {
      // 다른 연결로 대체된 경우가 아니면 뷰어에게 알림 (P2P 는 계속될 수 있음)
      if (code !== 4000) {
        for (const v of this.viewerSockets(att.id)) {
          try {
            v.send(JSON.stringify({ t: 'agent-offline' }));
          } catch {}
        }
        const agents = await this.getAgents();
        if (agents[att.id]) {
          agents[att.id].lastSeen = Date.now();
          await this.ctx.storage.put('agents', agents);
        }
      }
    }
    try {
      ws.close(1000);
    } catch {}
  }

  async webSocketError(ws) {
    return this.webSocketClose(ws, 1011);
  }
}

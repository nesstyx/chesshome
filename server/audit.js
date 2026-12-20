// audit.js — журнал событий + сигналы устройства + связанные аккаунты.
// Подключается в index.js ПЕРЕД require('./routes'), чтобы ловить все запросы.
const express = require('express');
const { app, io, db, authMiddleware, requireAdmin, adminSanitizeUser, rowToUser } = require('./core');

const NOISY   = /^(ping|pong|clock|tick|typing|move|premove|presence|heartbeat|time)/i; // шум не пишем
const PRIVATE = /dm|private|whisper|direct/i;   // содержимое ЛС в ленту не кладём — только длину
const SECRET  = /pass|token|secret|pgn|fen/i;   // эти поля вырезаем из превью
const SENSITIVE = /auth|login|token|pass|register/i; // у таких событий аргументы НЕ пишем вообще (там могут быть токены)
const HTTP_IGNORE = /\/(fp|sig)(\/|$)/;              // частые служебные запросы (heartbeat) в журнал не идут

const lc = (s) => (s ? String(s).toLowerCase() : null);
// кто владелец сокета — пробуем типичные места; если в ленте «гость» у ws-событий, пришлите core.js
const sockUser = (s) => lc(s.username || s.user?.username || s.data?.username || s.userData?.username);
const clientIp = (h, fallback) => (h['x-real-ip'] || (h['x-forwarded-for'] || '').split(',')[0] || fallback || '').toString().trim().replace('::ffff:', '');
const ip24 = (ip) => ip.includes(':') ? ip.split(':').slice(0, 4).join(':') : ip.split('.').slice(0, 3).join('.');

(async () => {
  for (const sql of [
    `CREATE TABLE IF NOT EXISTS audit_events(id BIGSERIAL PRIMARY KEY, ts TIMESTAMPTZ NOT NULL DEFAULT now(),
       type TEXT NOT NULL, actor TEXT, target TEXT, ip TEXT, ua TEXT, meta JSONB NOT NULL DEFAULT '{}')`,
    'CREATE INDEX IF NOT EXISTS audit_ts_i ON audit_events(ts DESC)',
    'CREATE INDEX IF NOT EXISTS audit_actor_i ON audit_events(actor, id DESC)',
    'CREATE INDEX IF NOT EXISTS audit_target_i ON audit_events(target, id DESC)',
    `CREATE TABLE IF NOT EXISTS user_signals(username TEXT NOT NULL, kind TEXT NOT NULL, value TEXT NOT NULL,
       first_seen TIMESTAMPTZ NOT NULL DEFAULT now(), last_seen TIMESTAMPTZ NOT NULL DEFAULT now(),
       hits INT NOT NULL DEFAULT 1, PRIMARY KEY(username, kind, value))`,
    'CREATE INDEX IF NOT EXISTS signals_kv_i ON user_signals(kind, value)',
  ]) await db(sql).catch((e) => console.error('[audit:init]', e.message));
})();

async function log(type, actor, target, ip, ua, meta = {}) {
  try {
    await db('INSERT INTO audit_events(type,actor,target,ip,ua,meta) VALUES($1,$2,$3,$4,$5,$6)',
      [type, lc(actor), lc(target), ip || null, (ua || '').slice(0, 300), meta]);
  } catch (e) { console.error('[audit]', e.message); }
}
async function signal(username, kind, value) {
  if (!username || !value) return;
  await db(`INSERT INTO user_signals(username,kind,value) VALUES($1,$2,$3)
    ON CONFLICT(username,kind,value) DO UPDATE SET last_seen=now(), hits=user_signals.hits+1`,
    [lc(username), kind, String(value).slice(0, 200)]).catch(() => {});
}
const seen = new Map(); // не чаще раза в 10 минут на пару пользователь+IP
function touch(u, ip, ua) {
  if (!u || !ip) return;
  const k = u + '|' + ip, now = Date.now();
  if (now - (seen.get(k) || 0) < 600000) return;
  seen.set(k, now); if (seen.size > 50000) seen.clear();
  signal(u, 'ip', ip); signal(u, 'ip24', ip24(ip)); signal(u, 'ua', ua);
}
const preview = (a) => { try { return JSON.stringify(a, (k, v) => SECRET.test(k) ? undefined : v).slice(0, 200); } catch { return ''; } };

// 1) все изменяющие HTTP-запросы — тело не пишем
app.use((req, res, next) => {
  res.on('finish', () => {
    const u = lc(req.user?.username), ip = clientIp(req.headers, req.ip), ua = req.headers['user-agent'];
    touch(u, ip, ua);
    if (['POST', 'PUT', 'PATCH', 'DELETE'].includes(req.method) && res.statusCode < 500 && !HTTP_IGNORE.test(req.originalUrl.split('?')[0]))
      log('http', u, null, ip, ua, { m: req.method, url: req.originalUrl.split('?')[0], status: res.statusCode });
  });
  next();
});

// 2) все события сокетов, кроме шумных
io.on('connection', (socket) => {
  const ip = clientIp(socket.handshake.headers, socket.handshake.address), ua = socket.handshake.headers['user-agent'];
  // ник у сокета появляется после auth, поэтому connect и auth пишем с небольшой задержкой
  setTimeout(() => log('ws:connect', sockUser(socket), null, ip, ua), 1500);
  socket.onAny((ev, ...args) => {
    if (NOISY.test(ev)) return;
    const a = args[0];
    const t = a && typeof a === 'object' ? (a.to ?? a.toUsername ?? a.recipient ?? a.opponent ?? a.target) : null;
    const meta = SENSITIVE.test(ev) ? {} : PRIVATE.test(ev) ? { len: JSON.stringify(a ?? '').length } : { preview: preview(a) };
    setTimeout(() => {
      const u = sockUser(socket); touch(u, ip, ua);
      log('ws:' + ev, u, typeof t === 'string' ? t : null, ip, ua, meta);
    }, /auth|login/i.test(ev) ? 800 : 0);
  });
  socket.on('disconnect', () => log('ws:disconnect', sockUser(socket), null, ip, ua));
});

// 3) связанные аккаунты: чем реже значение сигнала, тем оно весомее (VPN/общий IP обесцениваются сами)
const W = { dev: 100, hw: 25, canvas: 15, audio: 15, gpu: 8, ip: 10, ip24: 4, tzlang: 4, ua: 3 };
async function hours(u) {
  const { rows } = await db(`SELECT EXTRACT(HOUR FROM ts AT TIME ZONE 'UTC')::int h, COUNT(*)::int c
    FROM audit_events WHERE actor=$1 AND ts>now()-interval '60 days' GROUP BY 1`, [u]);
  const v = Array(24).fill(0); rows.forEach((r) => v[r.h] = r.c); return v;
}
const cos = (a, b) => { let d = 0, x = 0, y = 0; for (let i = 0; i < 24; i++) { d += a[i] * b[i]; x += a[i] ** 2; y += b[i] ** 2; } return x && y ? d / Math.sqrt(x * y) : 0; };

async function linked(u) {
  const { rows } = await db(`
    SELECT s.kind, o.username AS other,
      (SELECT COUNT(DISTINCT username) FROM user_signals x WHERE x.kind=s.kind AND x.value=s.value) AS sharers
    FROM user_signals s JOIN user_signals o ON o.kind=s.kind AND o.value=s.value AND o.username<>s.username
    WHERE s.username=$1 LIMIT 5000`, [u]);
  const by = new Map();
  for (const r of rows) {
    const e = by.get(r.other) || { username: r.other, sum: 0, why: [] };
    e.sum += (W[r.kind] || 2) / Math.log2(Math.max(2, +r.sharers));
    e.why.push(r.kind + (+r.sharers > 2 ? ' (делят ' + r.sharers + ')' : ''));
    by.set(r.other, e);
  }
  const top = [...by.values()].sort((a, b) => b.sum - a.sum).slice(0, 20);
  const mine = await hours(u);
  for (const e of top) { // ритм активности по часам — устойчив к смене ОС и VPN
    const theirs = await hours(e.username);
    if (mine.reduce((p, c) => p + c, 0) >= 30 && theirs.reduce((p, c) => p + c, 0) >= 30) {
      const c = cos(mine, theirs);
      if (c > 0.85) { e.sum += 15 * (c - 0.85) / 0.15; e.why.push('ритм активности ' + Math.round(c * 100) + '%'); }
    }
    e.score = Math.round(100 * (1 - Math.exp(-e.sum / 40)));
  }
  return top.sort((a, b) => b.score - a.score);
}

const r = express.Router();
const admin = [authMiddleware, requireAdmin];

r.post('/fp', authMiddleware, express.json({ limit: '8kb' }), async (req, res) => {
  const b = req.body || {};
  for (const k of ['dev', 'hw', 'gpu', 'canvas', 'audio', 'tzlang']) await signal(req.user.username, k, b[k]);
  res.json({ ok: true });
});

r.get('/admin/events', ...admin, async (req, res) => {
  try {
    const p = [+req.query.since || 0], w = ['id>$1'];
    if (req.query.nosvc === '1') w.push("type NOT IN ('ws:connect','ws:disconnect','ws:auth')");
    if (req.query.type) { p.push(req.query.type + '%'); w.push(`type LIKE $${p.length}`); }
    if (req.query.user) { p.push(lc(req.query.user)); w.push(`(actor=$${p.length} OR target=$${p.length})`); }
    p.push(Math.min(+req.query.limit || 100, 500));
    const { rows } = await db(`SELECT id,ts,type,actor,target,ip,meta FROM audit_events
      WHERE ${w.join(' AND ')} ORDER BY id DESC LIMIT $${p.length}`, p);
    res.json(rows);
  } catch (e) { res.status(500).json({ error: e.message }); }
});

r.get('/admin/user/:username/dossier', ...admin, async (req, res) => {
  try {
    const u = lc(req.params.username);
    const ur = await db('SELECT * FROM users WHERE LOWER(username)=$1', [u]);
    if (!ur.rows[0]) return res.status(404).json({ error: 'Не найден' });
    const [ev, sig] = await Promise.all([
      db('SELECT id,ts,type,actor,target,ip,meta FROM audit_events WHERE actor=$1 OR target=$1 ORDER BY id DESC LIMIT 100', [u]),
      db('SELECT kind,value,first_seen,last_seen,hits FROM user_signals WHERE username=$1 ORDER BY kind,last_seen DESC', [u]),
    ]);
    log('admin:dossier', req.user.username, u, clientIp(req.headers, req.ip), req.headers['user-agent']); // доступ админов к досье тоже журналируется
    res.json({ user: adminSanitizeUser(rowToUser(ur.rows[0])), events: ev.rows, signals: sig.rows, linked: await linked(u) });
  } catch (e) { res.status(500).json({ error: e.message }); }
});

app.use('/api', r);
module.exports = { log, signal };
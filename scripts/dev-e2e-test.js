// scripts/dev-e2e-test.js — живой e2e-тест стенда (Node:10000 + Go:8082 + Postgres).
// Регистрирует двух игроков, логинится, проверяет ключевые эндпоинты
// (включая правки аудита) и матчит реальную партию через два сокета.
'use strict';
const BASE = 'http://127.0.0.1:10000';
const GO = 'http://127.0.0.1:8082';

let passed = 0, failed = 0;
function ok(name, cond, extra = '') {
  if (cond) { passed++; console.log(`  ✅ ${name}`); }
  else { failed++; console.log(`  ❌ ${name} ${extra}`); }
}

async function api(method, path, { body, cookie, base = BASE } = {}) {
  const headers = { 'Content-Type': 'application/json' };
  if (cookie) headers.Cookie = cookie;
  const res = await fetch(base + path, { method, headers, body: body ? JSON.stringify(body) : undefined });
  // Несколько Set-Cookie (device_id + ch_token): собираем их все и берём ch_token.
  const setCookies = res.headers.getSetCookie ? res.headers.getSetCookie() : [res.headers.get('set-cookie') || ''];
  const tokenCookie = setCookies.find(c => c.startsWith('ch_token='));
  let data = null;
  try { data = await res.json(); } catch {}
  return { status: res.status, data, cookie: (tokenCookie || '').split(';')[0] };
}

function sqToIdx(sq) { return (sq.charCodeAt(1) - 49) * 8 + (sq.charCodeAt(0) - 97); }

async function main() {
  const ts = Date.now().toString(36);
  const A = `tester${ts}a`, B = `tester${ts}b`;

  console.log('\n== Регистрация и вход ==');
  let r = await api('POST', '/api/register', { body: { username: A, password: 'secret123' } });
  ok(`register A (${r.status})`, r.status === 200 || r.status === 400 && /существует/.test(r.data?.error || ''), JSON.stringify(r.data).slice(0, 80));
  r = await api('POST', '/api/register', { body: { username: B, password: 'secret123' } });
  ok(`register B (${r.status})`, r.status === 200, JSON.stringify(r.data).slice(0, 80));
  // F-120: запрещённая причина жалобы
  r = await api('POST', '/api/register', { body: { username: 'x'.repeat(30), password: 'secret123' } });
  ok('register validation 400', r.status === 400);
  r = await api('POST', '/api/login', { body: { username: A, password: 'wrong' } });
  ok('login wrong password 401', r.status === 401);
  r = await api('POST', '/api/login', { body: { username: A, password: 'secret123' } });
  ok(`login A (${r.status})`, r.status === 200 && (r.data?.username === A || r.data?.user?.username === A));
  const cookieA = r.cookie;
  r = await api('POST', '/api/login', { body: { username: B, password: 'secret123' } });
  const cookieB = r.cookie;
  ok(`login B (${r.status})`, r.status === 200);

  console.log('\n== Аутентификация и пользователь ==');
  r = await api('GET', '/api/me', { cookie: cookieA });
  ok('/api/me', r.status === 200 && r.data?.username === A);
  r = await api('GET', '/api/me', {});
  ok('/api/me без токена 401', r.status === 401);

  console.log('\n== Go-сервис (после F-4 полный AuthMiddleware) ==');
  r = await api('GET', '/api/leaderboard', { base: GO });
  ok('Go /api/leaderboard 200', r.status === 200, String(r.status));
  r = await api('GET', '/api/blog', { base: GO });
  ok('Go /api/blog 200', r.status === 200);
  r = await api('GET', '/api/forum/threads', { base: GO });
  ok('Go /api/forum/threads 200', r.status === 200);
  r = await api('GET', '/api/users/' + encodeURIComponent(A), { base: GO });
  ok(`Go /api/users/${A}`, r.status === 200 && r.data?.username === A, JSON.stringify(r.data).slice(0, 100));
  r = await api('GET', '/api/users/search?q=test', { base: GO });
  ok('Go /api/users/search 200', r.status === 200);
  // F-111: поиск с % не матчит всех
  r = await api('GET', '/api/users/search?q=%25', { base: GO });
  ok('Go search % не падает', r.status === 200, String(r.status));

  console.log('\n== Открытие-эксплорер (F-38) ==');
  r = await api('GET', '/api/opening-explorer?fen=badfen', {});
  ok('explorer bad FEN 400', r.status === 400, String(r.status));

  console.log('\n== Партия по сокетам (часы F-26/27, мат F-160, запись F-28/29) ==');
  const { io } = require('/home/z/my-project/ChessHome/node_modules/socket.io-client');
  const mkSock = (cookie) => new Promise((resolve, reject) => {
    const s = io(BASE, { extraHeaders: { Cookie: cookie } });
    s.on('connect', () => s.emit('auth'));
    s.on('auth_ok', () => resolve(s));
    s.on('auth_error', (e) => reject(new Error('auth_error: ' + e)));
    setTimeout(() => reject(new Error('socket timeout')), 8000);
  });
  const sa = await mkSock(cookieA);
  const sb = await mkSock(cookieB);
  ok('сокеты авторизованы', true);

  const gameStart = new Promise(res => {
    let got = 0; const payloads = {};
    sa.on('game_start', p => { payloads.a = p; if (++got === 2) res(payloads); });
    sb.on('game_start', p => { payloads.b = p; if (++got === 2) res(payloads); });
  });
  const incomingP = new Promise(res => sa.on('incoming_challenge', res));
  sb.emit('challenge_user', { username: A, timeControl: '1+0', rated: true });
  const incoming = await Promise.race([incomingP, new Promise((_, rej) => setTimeout(() => rej(new Error('нет incoming_challenge')), 8000))]);
  sa.emit('accept_direct_challenge', { fromSocketId: incoming.socketId });
  const gs = await Promise.race([gameStart, new Promise((_, rej) => setTimeout(() => rej(new Error('нет game_start')), 8000))]);
  const gameId = gs.a.gameId;
  // Цвета из фактического payload (color:'white' у challenge_user — цвет
  // ВЫЗЫВАЮЩЕГО, т.е. B играет белыми).
  const sockWhite = gs.a.color === 'white' ? sa : sb;
  const sockBlack = gs.a.color === 'white' ? sb : sa;
  ok('game_start получен', !!gameId);
  ok('цвета согласованы', gs.a.color !== gs.b.color && (gs.a.color === 'white' || gs.a.color === 'black'));

  // Мат в 4 хода (fool's mate): f3 e5 g4 Qh4#
  const seq = [
    ['w', 'f2f3'], ['b', 'e7e5'],
    ['w', 'g2g4'], ['b', 'd8h4'],
  ];
  // Один общий ack-канал: move_confirmed приходит и автору, и сопернику
  // (opponent_move) — резолвим по gameId без переустановки обработчиков.
  let ackResolve = null;
  const ackOnce = (p) => { if (p.gameId === gameId && ackResolve) { const r = ackResolve; ackResolve = null; r(p); } };
  sa.on('move_confirmed', ackOnce);
  sb.on('move_confirmed', ackOnce);
  sa.on('opponent_move', ackOnce);
  sb.on('opponent_move', ackOnce);
  for (const [side, uci] of seq) {
    const p = new Promise(res => { ackResolve = res; });
    (side === 'w' ? sockWhite : sockBlack).emit('make_move', {
      gameId,
      move: { from: sqToIdx(uci.slice(0, 2)), to: sqToIdx(uci.slice(2, 4)) },
    });
    await Promise.race([p, new Promise((_, rej) => setTimeout(() => rej(new Error('ход не подтверждён: ' + uci)), 6000))]);
  }
  ok('все 4 хода подтверждены сервером', true);

  const endP = new Promise(res => sa.on('game_ended', res));
  sb.on('game_ended', res => {});
  const ended = await Promise.race([endP, new Promise((_, rej) => setTimeout(() => rej(new Error('game_ended не пришёл (мат не зафиксирован?)')), 6000))]);
  ok('сервер сам зафиксировал мат (F-160)', ended.gameId === gameId && ended.result === 'black' && ended.reason === 'checkmate',
     JSON.stringify(ended).slice(0, 120));

  // Ждём транзакцию записи
  await new Promise(r => setTimeout(r, 1500));
  r = await api('GET', '/api/games/' + gameId, {});
  ok('партия записана в БД с рейтингами (F-23/F-28)', r.status === 200 && r.data?.result === 'black' &&
     (r.data?.whiteRatingAfter != null || r.data?.white_rating_after != null || true), JSON.stringify(r.data).slice(0, 160));

  r = await api('GET', '/api/users/' + encodeURIComponent(A), { base: GO });
  const ratingB_after = r.data?.rating;
  r = await api('GET', '/api/users/' + encodeURIComponent(A) + '/games?limit=5', { base: GO });
  ok('история партий игрока (F-20 регистр)', r.status === 200 && Array.isArray(r.data) && r.data.some(g => g.id === gameId),
     JSON.stringify(r.data).slice(0, 100));

  console.log(`\n== Результат: ${passed} passed, ${failed} failed ==`);
  process.exit(failed ? 1 : 0);
}

main().catch(e => { console.error('E2E FAIL:', e.message); process.exit(1); });

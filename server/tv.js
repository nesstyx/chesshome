// server/tv.js — ChessHome TV
// Топ-3 идущих партий по рейтингу, ходы в реальном времени, счётчик зрителей и чат зрителей.
//
// Как это работает:
//  • Все, кто открыл /tv, сидят в комнате 'tv' — туда рассылаются tv_top / tv_move / tv_end / tv_viewers.
//  • Чат и счётчик зрителей — по партиям: комната 'tvc:<gameId>' (в неё попадает тот, кто выбрал партию на экране).
//  • Игроки самой партии в чат зрителей не допускаются (чтобы им не подсказывали ходы).
//  • Хуки: onMove() — из sockets/games.js (после make_move), onGameEnd() — из game.service.js.

'use strict';

const { Chess } = require('chess.js');
const {
  io,
  activeGames,
  usersCache,
  liveClock,
  getUser,
  db,
  isVip,
  uuidv4,
  bannedIPs,
  bannedDevices,
  parseCookieHeader,
  verifyDeviceCookie,
  saveChatBan,
  emitToAdmins,
} = require('./core');
const moderation = require('./moderation');
const chatFilter = require('./sockets/chat'); // chatMessageHasBadWords, URL_TRIGGERS_RE

// НАСТРОЙКИ
const TOP_N          = 3;        // сколько партий показываем
const MIN_PLIES      = 2;        // партия попадает в топ, когда сделан хотя бы 1 полный ход
const RECOMPUTE_MS   = 2500;     // как часто пересчитываем топ
const END_HOLD_MS    = 10000;    // сколько держим на экране закончившуюся партию (виден результат)
const CHAT_HISTORY   = 100;      // сообщений в истории чата партии
const CHAT_MAX_LEN   = 200;
const DEFAULT_RATING = 1200;

const ROOM_TV  = 'tv';
const roomChat = (gameId) => 'tvc:' + gameId;

// СОСТОЯНИЕ
let topIds = [];                // id партий в порядке показа (лучшая первой)
const gStates = new Map();      // gameId -> { chess, sans, last, ply, broken, players:[low,low] }
const chats   = new Map();      // gameId -> [msg]
const held    = new Map();      // gameId -> timer (закончившаяся партия ещё на экране)

// ПОМОЩНИКИ
const sqName = (i) => String.fromCharCode(97 + (i % 8)) + (Math.floor(i / 8) + 1);

function ratingOf(name) {
  const r = Number(usersCache.get(String(name || '').toLowerCase())?.rating);
  return Number.isFinite(r) ? r : DEFAULT_RATING;
}

function unref(t) { if (t && typeof t.unref === 'function') t.unref(); return t; }

// Состояние позиции партии (для FEN и SAN). Продвигается инкрементально по game.moves.
function syncState(game) {
  let st = gStates.get(game.id);
  if (!st || st.ply > game.moves.length) {
    st = {
      chess: new Chess(), sans: [], last: null, ply: 0, broken: false,
      players: [String(game.white).toLowerCase(), String(game.black).toLowerCase()],
    };
    gStates.set(game.id, st);
  }
  while (!st.broken && st.ply < game.moves.length) {
    const m = game.moves[st.ply];
    const from = sqName(m.from), to = sqName(m.to);
    const promo = m.promotion ? String(m.promotion).toLowerCase() : undefined;
    let res = null;
    try { res = st.chess.move({ from, to, promotion: promo }); } catch (e) { /* пробуем ниже */ }
    if (!res) { try { res = st.chess.move({ from, to, promotion: 'q' }); } catch (e) { /* сломана */ } }
    if (!res) { st.broken = true; break; }
    st.sans.push(res.san);
    st.last = { from: m.from, to: m.to };
    st.ply++;
  }
  return st;
}

function fenOf(game, st) {
  if (!st.broken) return st.chess.fen();
  return (game._board && game._board._fen) || null;
}

function clockRunning(game) {
  return game.lastMoveAt != null && !(game.firstMoveDeadline && game.moves.length < 2);
}

// Полный снимок партии для клиента
function snapshot(game) {
  const st  = syncState(game);
  const now = Date.now();
  const clk = liveClock(game, now);
  return {
    id: game.id,
    white: game.white, black: game.black,
    whiteRating: ratingOf(game.white), blackRating: ratingOf(game.black),
    timeControl: game.timeControl || null,
    rated: game.rated !== false,
    tournamentId: game.tournamentId || null,
    tournamentName: game.tournamentName || null,
    fen: fenOf(game, st),
    sans: st.sans.slice(),
    last: st.last,
    ply: game.moves.length,
    turn: game.turn,
    whiteTime: clk.whiteTime ?? null,
    blackTime: clk.blackTime ?? null,
    running: clockRunning(game),
    serverAt: now,
  };
}

// ЗРИТЕЛИ
function uniqueViewers(roomName) {
  const room = io.sockets.adapter.rooms.get(roomName);
  if (!room) return 0;
  const keys = new Set();
  for (const sid of room) {
    const s = io.sockets.sockets.get(sid);
    if (!s) continue;
    keys.add(s.username ? 'u:' + String(s.username).toLowerCase() : 's:' + sid);
  }
  return keys.size;
}

function viewerCounts() {
  const games = {};
  for (const id of topIds) games[id] = uniqueViewers(roomChat(id));
  return { total: uniqueViewers(ROOM_TV), games };
}

let viewersTimer = null;
function scheduleViewers() {
  if (viewersTimer) return;
  viewersTimer = unref(setTimeout(() => {
    viewersTimer = null;
    io.to(ROOM_TV).emit('tv_viewers', viewerCounts());
  }, 700));
}

// ТОП-3
function candidates() {
  const out = [];
  for (const g of activeGames.values()) {
    if (g._finishing) continue;
    if (!Array.isArray(g.moves) || g.moves.length < MIN_PLIES) continue;
    out.push({ g, score: (ratingOf(g.white) + ratingOf(g.black)) / 2 });
  }
  out.sort((a, b) =>
    b.score - a.score ||
    b.g.moves.length - a.g.moves.length ||
    (a.g.createdAt || 0) - (b.g.createdAt || 0));
  return out.slice(0, TOP_N).map(x => x.g);
}

function buildTopPayload() {
  const games = [];
  for (const id of topIds) {
    const g = activeGames.get(id);
    if (g) games.push(snapshot(g));
  }
  return { games, viewers: viewerCounts(), serverAt: Date.now() };
}

function kickFromChatRoom(gameId) {
  const room = io.sockets.adapter.rooms.get(roomChat(gameId));
  if (!room) return;
  for (const sid of [...room]) {
    const s = io.sockets.sockets.get(sid);
    if (!s) continue;
    s.leave(roomChat(gameId));
    if (s._tvFocus === gameId) s._tvFocus = null;
  }
}

function recompute() {
  // Пока на экране «висит» закончившаяся партия — состав не меняем.
  if (held.size) return;
  const next = candidates();
  const nextIds = next.map(g => g.id);
  const same = nextIds.length === topIds.length && nextIds.every(id => topIds.includes(id));
  if (same) return;

  const removed = topIds.filter(id => !nextIds.includes(id));
  topIds = nextIds;
  for (const g of next) syncState(g);            // состояния создаём заранее (нужны для проверки «игрок ли это»)
  for (const id of removed) {
    gStates.delete(id);
    chats.delete(id);
    kickFromChatRoom(id);
  }
  io.to(ROOM_TV).emit('tv_top', buildTopPayload());
}

let recomputeSoon = null;
function scheduleRecompute() {
  if (recomputeSoon) return;
  recomputeSoon = unref(setTimeout(() => { recomputeSoon = null; recompute(); }, 150));
}
unref(setInterval(() => { try { recompute(); } catch (e) { console.error('[tv] recompute:', e); } }, RECOMPUTE_MS));

// ХУКИ ИЗ ИГРОВОГО КОДА
// Вызывается после каждого принятого хода (sockets/games.js, make_move).
function onMove(game) {
  if (game.moves.length === MIN_PLIES) scheduleRecompute();   // партия стала «подходящей»
  if (!topIds.includes(game.id)) return;
  const st = syncState(game);
  io.to(ROOM_TV).emit('tv_move', {
    gameId: game.id,
    san: st.sans[st.sans.length - 1] || null,
    fen: fenOf(game, st),
    last: st.last,
    ply: game.moves.length,
    turn: game.turn,
    whiteTime: game.whiteTime ?? null,
    blackTime: game.blackTime ?? null,
    running: clockRunning(game),
    serverAt: Date.now(),
  });
}

// Вызывается из endGameAuthoritative после успешного сохранения партии.
function onGameEnd(game, payload) {
  const id = game.id;
  if (!topIds.includes(id)) { scheduleRecompute(); return; }
  io.to(ROOM_TV).emit('tv_end', { gameId: id, result: payload.result, reason: payload.reason });
  const old = held.get(id); if (old) clearTimeout(old);
  held.set(id, unref(setTimeout(() => { held.delete(id); recompute(); }, END_HOLD_MS)));
}

// ЧАТ ЗРИТЕЛЕЙ
function isPlayerOf(gameId, username) {
  const st = gStates.get(gameId);
  const low = String(username || '').toLowerCase();
  return !!(st && low && st.players.includes(low));
}

function visibleHistory(gameId, username) {
  return (chats.get(gameId) || []).filter(m => !m.shadowHidden || m.username === username);
}

function focus(socket, gameId) {
  if (!socket._tvJoined || typeof gameId !== 'string') return;
  if (socket._tvFocus && socket._tvFocus !== gameId) {
    socket.leave(roomChat(socket._tvFocus));
    socket._tvFocus = null;
  }
  if (!topIds.includes(gameId)) {
    socket.emit('tv_chat_history', { gameId, messages: [], unavailable: true });
    scheduleViewers();
    return;
  }
  if (isPlayerOf(gameId, socket.username)) {
    socket.emit('tv_chat_locked', { gameId, reason: 'player' });
    scheduleViewers();
    return;
  }
  socket.join(roomChat(gameId));
  socket._tvFocus = gameId;
  socket.emit('tv_chat_history', { gameId, messages: visibleHistory(gameId, socket.username) });
  scheduleViewers();
}

function leaveAll(socket) {
  if (socket._tvFocus) { socket.leave(roomChat(socket._tvFocus)); socket._tvFocus = null; }
  if (socket._tvJoined) { socket.leave(ROOM_TV); socket._tvJoined = false; }
  scheduleViewers();
}

async function handleChat(socket, socketIP, { gameId, message } = {}) {
  if (!socket.username) { socket.emit('error', 'Войдите в аккаунт, чтобы писать в чат'); return; }
  if (typeof gameId !== 'string' || socket._tvFocus !== gameId || !topIds.includes(gameId)) return;
  if (isPlayerOf(gameId, socket.username)) return;
  const text = (typeof message === 'string' ? message : '').trim().slice(0, CHAT_MAX_LEN);
  if (!text) return;
  const now = Date.now();

  // Анти-спам — те же пороги, что в глобальном чате (синхронно, до обращения к БД)
  socket._tvMsgs = (socket._tvMsgs || []).filter(t => now - t < 10000);
  socket._tvMsgs.push(now);
  if (socket._tvMsgs.length > 5) { socket.emit('error', 'Слишком много сообщений. Притормози!'); return; }
  if (socket._lastTvChatAt && now - socket._lastTvChatAt < 1500) { socket.emit('error', 'Не так быстро!'); return; }
  socket._lastTvChatAt = now;

  const low = socket.username.toLowerCase();
  let user = await getUser(low);
  try {
    const fr = await db('SELECT banned, ban_reason, shadow_banned FROM users WHERE username_low = $1', [low]);
    const row = fr.rows[0];
    if (!row) user = null;
    else if (user) {
      user.banned = !!row.banned;
      user.banReason = row.ban_reason || null;
      user.shadowBanned = !!row.shadow_banned;
    }
  } catch (e) { console.error('[tv_chat ban recheck]', e.message); }

  const devId = verifyDeviceCookie(parseCookieHeader(socket.handshake.headers.cookie).ch_device_id);
  if (!user || user.banned || bannedIPs.has(socketIP) || (devId && bannedDevices.has(devId))) {
    socket.emit('banned', { reason: user?.banReason || 'Аккаунт заблокирован' });
    socket.disconnect(true);
    return;
  }

  if (!global.chatBans) global.chatBans = new Map();
  const unbanAt = global.chatBans.get(low);
  if (unbanAt && unbanAt > now) {
    socket.emit('chat_banned', { until: unbanAt });
    socket.emit('error', `Вы забанены в чате ещё ${Math.ceil((unbanAt - now) / 60000)} мин. Читайте правила платформы.`);
    return;
  } else if (unbanAt) { global.chatBans.delete(low); }

  const isAdmin = user.role === 'admin';

  // Эскалация мьютов, как в глобальном чате: 15 → 60 → 1440 минут
  const autoMute = async (reason) => {
    console.warn(`[TvChatAutoMute] ${socket.username} — ${reason}`);
    if (!global.chatStrikes) global.chatStrikes = new Map();
    const strikes = (global.chatStrikes.get(low) || 0) + 1;
    global.chatStrikes.set(low, strikes);
    const minutes = strikes >= 3 ? 1440 : strikes === 2 ? 60 : 15;
    const until = Date.now() + minutes * 60 * 1000;
    global.chatBans.set(low, until);
    saveChatBan(low, until).catch(() => {});
    socket.emit('error', `Вы замучены в чате на ${minutes} мин. Причина: ${reason}`);
    emitToAdmins('anticheat_alert', { username: socket.username, message: `🔇 Автомьют ${minutes} мин (TV-чат): ${socket.username} — ${reason}` }).catch(() => {});
  };

  if (!isAdmin) {
    if (chatFilter.URL_TRIGGERS_RE.test(text)) { await autoMute('реклама/ссылки в чате'); return; }
    if (chatFilter.chatMessageHasBadWords(text)) { await autoMute('запрещённые слова'); return; }
  }

  if (socket._lastTvChatMsg === text) {
    socket._tvDup = (socket._tvDup || 0) + 1;
    if (!isAdmin && socket._tvDup >= 3) { await autoMute('флуд (дублирование)'); return; }
    socket.emit('error', 'Не повторяйся');
    return;
  }
  socket._lastTvChatMsg = text; socket._tvDup = 0;

  // За время await партия могла уйти из топа / зритель — переключиться
  if (socket._tvFocus !== gameId || !topIds.includes(gameId)) return;

  moderation.record({ username: socket.username, channel: 'tv-chat', text });

  const msg = {
    id: uuidv4(), gameId, username: socket.username, message: text,
    role: isAdmin ? 'admin' : 'user', timestamp: now,
    emoji: user.emoji || '', vip: isVip(user),
  };
  if (!chats.has(gameId)) chats.set(gameId, []);
  const list = chats.get(gameId);

  if (user.shadowBanned) {            // теневой бан: видит только автор
    msg.shadowHidden = true;
    list.push(msg); if (list.length > CHAT_HISTORY) list.shift();
    socket.emit('tv_chat', msg);
    return;
  }
  list.push(msg); if (list.length > CHAT_HISTORY) list.shift();
  io.to(roomChat(gameId)).emit('tv_chat', msg);
}

// РЕГИСТРАЦИЯ СОБЫТИЙ СОКЕТА
function register(socket, socketIP) {
  socket.on('tv_join', () => {
    socket._tvJoined = true;
    socket.join(ROOM_TV);
    socket.emit('tv_top', buildTopPayload());
    scheduleViewers();
  });
  socket.on('tv_leave', () => leaveAll(socket));
  socket.on('tv_focus', (data) => focus(socket, data && data.gameId));
  socket.on('tv_chat', (data) => handleChat(socket, socketIP, data));
  socket.on('disconnect', () => { if (socket._tvJoined) scheduleViewers(); });
}

module.exports = { register, onMove, onGameEnd, recompute };

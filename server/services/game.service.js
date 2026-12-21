// services/game.service.js — активные партии, часы, завершение игр
// Карты активных партий, серверные шахматные правила (chess.js-адаптер),
// авторитарные часы и финал партии, запись результатов и пересчёт
// рейтинга (Эло через Go-сервис с фолбэком на JS-формулу).
// Доступ к общим объектам (io, usersCache, findSocketByUsername)
//ленивый через require('../core'), чтобы избежать циклических
// зависимостей на этапе загрузки модулей.

const { db, withTransaction } = require('../db');

const tournamentService = require('./tournament.service');


// Активные партии
const activeGames       = new Map();

const tournamentGames   = new Map();

// Реванш: после завершения обычной (не турнирной) партии с хотя бы одним полным
// ходом запоминаем её параметры, чтобы игроки могли предложить друг другу
// сыграть ещё раз. Ключ — id только что завершённой партии.
// Запись: { white, black, timeControl, rated, offerBy, expiresAt }
// Игрок уже сидит в незавершённой партии (обычной или турнирной)?
// Клиент умеет вести только одну онлайн-партию (одна доска, события без
// фильтра по gameId), поэтому вторую параллельную партию не стартуем.
function isUserInGame(username) {
  const low = String(username).toLowerCase();
  for (const map of [activeGames, tournamentGames]) {
    for (const g of map.values()) {
      if (String(g.white).toLowerCase() === low || String(g.black).toLowerCase() === low) return true;
    }
  }
  return false;
}

// ── Личные встречи ───────────────────────────────────────────────────────
// Счёт между двумя игроками по таблице games (учитываются все записанные партии:
// обычные, товарищеские и турнирные). Клиент рисует плашку под доской:
// последние H2H_RECENT результатов, текущая партия и общий счёт.
// h2h_data: { gameId, a, b, games, aPts, bPts, recent:[очки a: 1 | 0.5 | 0, старые→новые] }
const H2H_RECENT = 20;

async function getHeadToHead(a, b) {
  const pair = "((white = $1 AND black = $2) OR (white = $2 AND black = $1))";
  const agg = await db(
    "SELECT" +
    " COUNT(*) FILTER (WHERE (white = $1 AND result = 'white') OR (black = $1 AND result = 'black'))::int AS a_wins," +
    " COUNT(*) FILTER (WHERE (white = $2 AND result = 'white') OR (black = $2 AND result = 'black'))::int AS b_wins," +
    " COUNT(*) FILTER (WHERE result = 'draw')::int AS draws" +
    " FROM games WHERE " + pair, [a, b]);
  const last = await db(
    "SELECT white, result FROM games WHERE " + pair +
    " AND result IN ('white','black','draw') ORDER BY ended_at DESC LIMIT " + H2H_RECENT, [a, b]);
  const r = (agg.rows && agg.rows[0]) || {};
  const aWins = r.a_wins || 0, bWins = r.b_wins || 0, draws = r.draws || 0;
  const recent = last.rows.slice().reverse().map(g =>
    g.result === 'draw' ? 0.5 : ((g.result === 'white') === (g.white === a) ? 1 : 0));
  return { games: aWins + bWins + draws, aPts: aWins + draws / 2, bPts: bWins + draws / 2, recent };
}

// Без onlySocket — обоим игрокам (старт партии); с onlySocket — одному (реджойн).
async function sendHeadToHead(game, onlySocket) {
  try {
    const h = await getHeadToHead(game.white, game.black);
    const payload = Object.assign({ gameId: game.id, a: game.white, b: game.black }, h);
    if (onlySocket) { onlySocket.emit('h2h_data', payload); return; }
    const core = require('../core');
    [core.findSocketByUsername(game.white), core.findSocketByUsername(game.black)]
      .forEach(sk => { if (sk) sk.emit('h2h_data', payload); });
  } catch (e) { console.warn('[h2h]', e.message); }
}
// ── /Личные встречи ──────────────────────────────────────────────────────

// ── Присутствие в партии ─────────────────────────────────────────────────
// Игрок «в игре», пока жив хотя бы один его сокет, который эту партию знает
// (получил game_start или сделал rejoin_game). Пропал последний такой сокет →
// через PRESENCE_GRACE_MS сопернику уходит opponent_presence {online:false}
// (серый кружок), а ещё через CLAIM_VICTORY_AFTER_MS с момента ухода он может
// объявить победу (claim_victory → endGameAuthoritative(..., 'abandoned')).
// Короткий разрыв (перезагрузка страницы, переподключение) серым не мигает.
const CLAIM_VICTORY_AFTER_MS = 30 * 1000;
const PRESENCE_GRACE_MS      = 3 * 1000;

function markUserInGame(username, gameId) {
  const core = require('../core');
  const ids = core.usernameToSocketId.get(String(username).toLowerCase());
  if (!ids) return;
  for (const id of ids) {
    const sock = core.io.sockets.sockets.get(id);
    if (!sock) continue;
    if (!sock._gameIds) sock._gameIds = new Set();
    sock._gameIds.add(gameId);
  }
}

function presencePayload(gameId, game, color) {
  const since = game._away && game._away[color];
  if (!since) return { gameId, online: true };
  return {
    gameId, online: false, awaySince: since, claimAfterMs: CLAIM_VICTORY_AFTER_MS,
    claimIn: Math.max(0, since + CLAIM_VICTORY_AFTER_MS - Date.now()),
  };
}

function onSocketDisconnect(socket) {
  if (!socket._gameIds || !socket._gameIds.size || !socket.username) return;
  const core = require('../core');
  const low = socket.username.toLowerCase();
  for (const gameId of socket._gameIds) {
    const game = activeGames.get(gameId);
    if (!game) continue;
    const color = game.white === socket.username ? 'white' : game.black === socket.username ? 'black' : null;
    if (!color) continue;
    let stillIn = false;
    const ids = core.usernameToSocketId.get(low);
    if (ids) {
      for (const id of ids) {
        if (id === socket.id) continue;
        const other = core.io.sockets.sockets.get(id);
        if (other && other._gameIds && other._gameIds.has(gameId)) { stillIn = true; break; }
      }
    }
    if (stillIn) continue;
    if (!game._away) game._away = {};
    if (game._away[color]) continue;
    const since = Date.now();
    game._away[color] = since;
    setTimeout(() => {
      if (activeGames.get(gameId) !== game || !game._away || game._away[color] !== since) return; // вернулся или партия закончилась
      const opp = core.findSocketByUsername(color === 'white' ? game.black : game.white);
      if (opp) opp.emit('opponent_presence', presencePayload(gameId, game, color));
    }, PRESENCE_GRACE_MS);
  }
}

const REMATCH_OFFER_TTL = 2 * 60 * 1000;
const rematchPool       = new Map();
setInterval(() => {
  const now = Date.now();
  for (const [id, r] of rematchPool) if (r.expiresAt <= now) rematchPool.delete(id);
}, 30 * 1000).unref();


// Часы партии — источник истины ТОЛЬКО сервер
// Сервер сам считает оставшееся время по game.lastMoveAt и не
// доверяет клиентским заявлениям о таймауте.
function liveClock(game, now) {
  let { whiteTime, blackTime } = game;
  // Первые два полухода (белые и ответ чёрных) идут под отдельным дедлайном
  // game.firstMoveDeadline — основное время не сгорает ни у кого, чтобы
  // скрытый дедлайн не «добивал» игрока при идущих основных часах.
  if (game.firstMoveDeadline && game.moves.length < 2) return { whiteTime, blackTime };
  if (game.lastMoveAt != null && whiteTime !== undefined) {
    const elapsed = (now - game.lastMoveAt) / 1000;
    if (game.turn === 'white') whiteTime = Math.max(0, whiteTime - elapsed);
    else                       blackTime = Math.max(0, blackTime - elapsed);
  }
  return { whiteTime, blackTime };
}


// Партия считается "реально сыгранной" для статистики (/api/stats) и
// профиля (gamesPlayed/wins/losses/draws/рейтинг) только если сделан
// хотя бы 1 полный ход — то есть сходили и белые, и чёрные (минимум
// 2 полухода в game.moves). Иначе, например, когда игрок вышел до
// ответного хода соперника, партия не должна засорять статистику.
function hasFullMove(game) {
  return Array.isArray(game.moves) && game.moves.length >= 2;
}


async function endGameAuthoritative(gameId, game, result, reason) {
  // Защита от повторного входа: гонка тика часов (раз в секунду) и ручного
  // game_over/resign одного из игроков могла завершить партию дважды.
  if (game._finishing) return;
  game._finishing = true;
  if (!activeGames.has(gameId) && !tournamentGames.has(gameId)) return; // уже завершена
  const isTournament = !!game.tournamentId;
  try {
    if (isTournament) {
      const t = tournamentService.tournaments.find(t => t.id === game.tournamentId);
      if (t) await tournamentService.finishTournamentGame(t, game, result, reason);
    } else if (hasFullMove(game)) {
      // Запись партии и обновление статистики — атомарно: сбой между двумя
      // отдельными операциями оставлял партию в истории без изменения
      // рейтинга. ON CONFLICT DO NOTHING + RETURNING защищает от двойной
      // обработки финиша (повтор не инкрементирует статистику повторно).
      const wLow = String(game.white).toLowerCase(), bLow = String(game.black).toLowerCase();
      if (wLow !== bLow) {
        await withTransaction(async (client) => {
          const inserted = await client.query(
            `INSERT INTO games (id, white, black, result, reason, moves, time_control, ended_at, berserk, accuracy, tournament_id, rated)
             VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
             ON CONFLICT (id) DO NOTHING
             RETURNING id`,
            [game.id, game.white, game.black, result, reason,
             JSON.stringify(game.moves || []), game.timeControl || null,
             Date.now(), JSON.stringify(game.berserk || null),
             JSON.stringify(game.accuracy || null), game.tournamentId || null,
             game.rated !== false]
          );
          if (inserted.rowCount === 0) return; // уже записана — статистику не трогаем
          await updateStatsTx(client, wLow, bLow, result, game.rated !== false, game);
        });
      }
    }
  } catch (err) {
    // Флаг _finishing остаётся: повторная попытка не должна задвоить финал.
    // Партия ещё в картах — рестарт/повторное событие сможет завершить её
    // корректно, а не потерять результат молча.
    console.error('[Game persistence]', err);
    game._finishing = false;
    return;
  }
  // Из памяти удаляем ТОЛЬКО после успешного сохранения в БД.
  activeGames.delete(gameId);
  tournamentGames.delete(gameId);
  const canRematch = !isTournament && hasFullMove(game);
  if (canRematch) {
    rematchPool.set(gameId, {
      white: game.white, black: game.black, timeControl: game.timeControl,
      rated: game.rated !== false, offerBy: null, expiresAt: Date.now() + REMATCH_OFFER_TTL,
    });
  }
  const core = require('../core');
  // rematch: true — клиент показывает кнопку «Реванш» (см. rematchPool выше)
  const payload = { gameId, result, reason, white: game.white, black: game.black, rematch: canRematch, recorded: hasFullMove(game) };
  [core.findSocketByUsername(game.white), core.findSocketByUsername(game.black)].forEach(s => s?.emit('game_ended', payload));
  // ChessHome TV: сообщаем зрителям результат и обновляем топ-3
  try { require('../tv').onGameEnd(game, payload); } catch (e) { console.error('[tv] onGameEnd:', e.message); }
}


// Каждую секунду проверяем все активные партии на падение флага —
// независимо от того, что показывает (или не показывает) клиент.
// Тело тика обёрнуто в try/catch: ошибка БД/логики внутри одного тика
// не должна ронять процесс Node.js необработанным rejection.
setInterval(() => {
  try {
    const now = Date.now();
    for (const [gameId, game] of activeGames.entries()) {
      // Дедлайн первого хода: просрочка авторитарно завершает партию
      // сервером, без участия клиента. Турнирные партии обслуживает
      // тик tournament.service.js (там свой дедлайн FIRST_MOVE_TIMEOUT).
      // moves.length 0 — белые не сходили (побеждают чёрные);
      // moves.length 1 — белые сходили, а чёрные не ответили
      // (дедлайн им продлевался в sockets.js, побеждают белые).
      if (!game.tournamentId && game.firstMoveDeadline && now > game.firstMoveDeadline) {
        if (game.moves.length === 0) {
          console.log(`[Clock] Первый ход просрочен: ${game.white} (белые) в игре ${gameId}`);
          endGameAuthoritative(gameId, game, 'black', 'timeout_firstmove')
            .catch(e => console.error('[Clock]', e.message));
        } else if (game.moves.length === 1) {
          console.log(`[Clock] Ответный ход просрочен: ${game.black} (чёрные) в игре ${gameId}`);
          endGameAuthoritative(gameId, game, 'white', 'timeout_firstmove')
            .catch(e => console.error('[Clock]', e.message));
        }
        continue;
      }
      if (game.whiteTime === undefined || game.blackTime === undefined) continue;
      const { whiteTime, blackTime } = liveClock(game, now);
      if (whiteTime <= 0) endGameAuthoritative(gameId, game, 'black', 'timeout').catch(e => console.error('[Clock]', e.message));
      else if (blackTime <= 0) endGameAuthoritative(gameId, game, 'white', 'timeout').catch(e => console.error('[Clock]', e.message));
    }
  } catch (e) {
    console.error('[Clock tick]', e);
  }
}, 1000);


async function recordGame(game, result, reason) {
  // Товарищеские (нерейтинговые) партии тоже сохраняются в историю — просто
  // без пересчёта рейтинга (см. updateStats и её вызовы ниже). Турнирные
  // партии всегда рейтинговые.
  const rated = game.tournamentId ? true : (game.rated !== false);
  await db(`
    INSERT INTO games (id, white, black, result, reason, moves, time_control, ended_at, berserk, accuracy, tournament_id, rated)
    VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
    ON CONFLICT (id) DO NOTHING
  `, [game.id, game.white, game.black, result, reason,
      JSON.stringify(game.moves || []), game.timeControl || null,
      Date.now(), JSON.stringify(game.berserk || null),
      JSON.stringify(game.accuracy || null), game.tournamentId || null, rated]);
}


const RATING_SERVICE_URL = process.env.RATING_SERVICE_URL || 'http://127.0.0.1:8081/api/rating/calculate';

// Локальная формула Эло (K=32) — идентична Go-сервису ratingsystem/ratingCalculate.go
// и JS-фолбэку ниже; используется, когда рейтинги успели измениться, пока мы
// держим блокировку (пересчёт от ЗАБЛОКИРОВАННЫХ значений без сети).
function localElo(wRating, bRating, result) {
  const K = 32;
  const expW = 1 / (1 + Math.pow(10, (bRating - wRating) / 400));
  const sW = result === 'white' ? 1 : result === 'black' ? 0 : 0.5;
  return {
    white: Math.round(wRating + K * (sW - expW)),
    black: Math.round(bRating + K * ((1 - sW) - (1 - expW))),
  };
}


// Считает новые рейтинги через Go-сервис. Если он недоступен, падаем
// на прежнюю JS-формулу, чтобы партия не зависла из-за отказа Go.
async function calcNewRatings(wRating, bRating, result) {
  try {
    const res = await fetch(RATING_SERVICE_URL, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ whiteRating: wRating, blackRating: bRating, result }),
      signal: AbortSignal.timeout(2000),
    });
    if (!res.ok) throw new Error('HTTP ' + res.status);
    const data = await res.json();
    return { white: data.whiteRating, black: data.blackRating };
  } catch (e) {
    console.error('[Rating] Go-сервис недоступен, считаю на JS:', e.message);
    return localElo(wRating, bRating, result);
  }
}


// Обновление статистики внутри открытой транзакции (см. endGameAuthoritative):
// SELECT ... FOR UPDATE блокирует строки обоих игроков, инкременты — одним
// атомарным UPDATE, кэш синхронизируется из фактических значений БД.
// Ratings-история (для графика в профиле) пишется в той же транзакции.
async function updateStatsTx(client, wLow, bLow, result, rated, game) {
  const core = require('../core');
  // Рейтинги для расчёта читаем внутри транзакции — уже консистентные.
  let newRatingW, newRatingB;
  let ratingW0, ratingB0;
  if (rated) {
    const cur = await client.query(
      `SELECT username_low, rating FROM users WHERE username_low IN ($1, $2)`,
      [wLow, bLow]
    );
    const rowW0 = cur.rows.find(x => x.username_low === wLow);
    const rowB0 = cur.rows.find(x => x.username_low === bLow);
    if (!rowW0 || !rowB0) return;
    ratingW0 = rowW0.rating; ratingB0 = rowB0.rating;
    const nr = await localElo(ratingW0, ratingB0, result);
    newRatingW = Math.max(100, nr.white);
    newRatingB = Math.max(100, nr.black);
  }
  const r = await client.query(
    `SELECT id, username, username_low, rating, games_played, wins, losses, draws
       FROM users WHERE username_low IN ($1, $2) ORDER BY username_low FOR UPDATE`,
    [wLow, bLow]
  );
  if (r.rows.length < 2) return;
  const rowW = r.rows.find(x => x.username_low === wLow);
  const rowB = r.rows.find(x => x.username_low === bLow);
  if (!rowW || !rowB) return;
  const incW = result === 'white' ? 'games_played = games_played + 1, wins = wins + 1' : result === 'black' ? 'games_played = games_played + 1, losses = losses + 1' : 'games_played = games_played + 1, draws = draws + 1';
  const incB = result === 'white' ? 'games_played = games_played + 1, losses = losses + 1' : result === 'black' ? 'games_played = games_played + 1, wins = wins + 1' : 'games_played = games_played + 1, draws = draws + 1';
  const upd = await client.query(
    `UPDATE users SET ${rated ? 'rating = $2,' : ''} ${incW}
       WHERE username_low = $1 RETURNING rating, games_played, wins, losses, draws`,
    rated ? [wLow, newRatingW] : [wLow]
  );
  const updB = await client.query(
    `UPDATE users SET ${rated ? 'rating = $2,' : ''} ${incB}
       WHERE username_low = $1 RETURNING rating, games_played, wins, losses, draws`,
    rated ? [bLow, newRatingB] : [bLow]
  );
  // Реальные рейтинги до/после — для графика истории в профиле (F-23).
  if (rated && game && game.id) {
    await client.query(
      `UPDATE games SET white_rating_before = $2, black_rating_before = $3,
              white_rating_after = $4, black_rating_after = $5
         WHERE id = $1 AND white_rating_before IS NULL`,
      [game.id,
       ratingW0 ?? rowW.rating, ratingB0 ?? rowB.rating,
       upd.rows[0]?.rating ?? newRatingW, updB.rows[0]?.rating ?? newRatingB]
    );
  }
  // Синхронизируем кэш из фактических значений БД (а не из локальных объектов)
  const sync = async (low, row) => {
    if (!row) return;
    const u = await core.getUser(low);
    if (u) {
      Object.assign(u, { rating: row.rating, gamesPlayed: row.games_played, wins: row.wins, losses: row.losses, draws: row.draws });
      core.cacheUser(u);
    }
  };
  await sync(wLow, upd.rows[0]);
  await sync(bLow, updB.rows[0]);
}

// Обёртка для турнирного сервиса (finishTournamentGame): отдельная транзакция
// на статистику, когда запись партии уже выполнена.
async function updateStats(white, black, result, rated = true) {
  const wLow = String(white).toLowerCase(), bLow = String(black).toLowerCase();
  if (wLow === bLow) return;
  try {
    await withTransaction(async (client) => {
      await updateStatsTx(client, wLow, bLow, result, rated, null);
    });
  } catch (e) {
    console.error('[updateStats]', e.message);
  }
}


// Товарищеская партия по вызову из лобби
// До первого хода белые часы не сгорают вовсе (см. liveClock), поэтому
// бездействие ограничено отдельным дедлайном: через 30с без хода сервер
// завершает партию авторитарно (timeout_firstmove).
const FRIENDLY_FIRST_MOVE_TIMEOUT = 30 * 1000;

function startGame(acceptorSocket, challenge) {
  const core = require('../core');
  const gameId = core.uuidv4();
  let white, black;
  if (challenge.color === 'white')      { white = challenge.from; black = acceptorSocket.username; }
  else if (challenge.color === 'black') { white = acceptorSocket.username; black = challenge.from; }
  else { if (Math.random() > 0.5) { white = challenge.from; black = acceptorSocket.username; } else { white = acceptorSocket.username; black = challenge.from; } }
  const [tcBase, tcIncStr] = challenge.timeControl.split('+');
  const tcInc = Number(tcIncStr);
  const tcSec = tcBase && tcBase.endsWith('s') ? (Number(tcBase.slice(0, -1)) || 15) : (Number(tcBase) || 10) * 60;
  const gameNow = Date.now();
  // Товарищеская партия: challenge.rated false явно выставляется при
  // создании вызова (post_challenge / challenge_user). По умолчанию — рейтинговая.
  const rated = challenge.rated !== false;
  const game = {
    id: gameId, white, black, turn: 'white', moves: [], createdAt: gameNow, lastActivity: gameNow,
    timeControl: challenge.timeControl, whiteTime: tcSec, blackTime: tcSec, tcIncrement: tcInc || 0,
    // До первого хода белых часы не тикают (lastMoveAt = null) — партия
    // живёт под защитой дедлайна firstMoveDeadline.
    lastMoveAt: null,
    firstMoveDeadline: gameNow + FRIENDLY_FIRST_MOVE_TIMEOUT,
    _board: serverChess.startBoard(), rated,
  };
  activeGames.set(gameId, game);
  const wR = core.usersCache.get(white.toLowerCase())?.rating ?? '?';
  const bR = core.usersCache.get(black.toLowerCase())?.rating ?? '?';
  // F-96: gameId помечаем только на сокетах, которым реально ушёл
  // game_start (findSocketByUsername — fanout на все сокеты юзера; раньше
  // blanket markUserInGame цеплял gameId и к DM-сокету шапки, который о
  // партии не знает — игрок никогда не становился «away»).
  const markSockets = (username) => {
    const ids = core.usernameToSocketId.get(String(username).toLowerCase());
    if (!ids) return;
    for (const sid of ids) {
      const sock = core.io.sockets.sockets.get(sid);
      if (sock) { if (!sock._gameIds) sock._gameIds = new Set(); sock._gameIds.add(gameId); }
    }
  };
  const startPayload = { gameId, timeControl: game.timeControl, rated, serverAt: Date.now(), lastMoveAt: game.lastMoveAt, firstMoveDeadline: game.firstMoveDeadline, whiteTime: game.whiteTime, blackTime: game.blackTime };
  const ws = core.findSocketByUsername(white), bs = core.findSocketByUsername(black);
  if (ws) ws.emit('game_start', { ...startPayload, color: 'white', opponent: black, opponentRating: bR });
  if (bs) bs.emit('game_start', { ...startPayload, color: 'black', opponent: white, opponentRating: wR });
  // _gameIds ставим только если сокеты вообще есть (emit выше был fanout);
  // при полном отсутствии сокетов игрок корректно числится вне партии.
  if (core.usernameToSocketId.has(String(white).toLowerCase())) markSockets(white);
  if (core.usernameToSocketId.has(String(black).toLowerCase())) markSockets(black);
  sendHeadToHead(game);
}


// Шахматные правила НА chess.js
// Вся логика правил — в библиотеке chess.js, модуль лишь адаптирует
// её к внутреннему формату партии:
// board   = { squares: Array(64) из null | [ТИП,'w'|'b'],
// turn: 'w'|'b', castling: {wK,wQ,bK,bQ}, epSquare: idx|-1 }
// move    = { from: 0..63, to: 0..63, promotion?: 'q'|'Q', ep?, castle? }
const serverChess = (() => {
  const { Chess } = require('chess.js');

  function indexToSquare(idx) {
    return String.fromCharCode(97 + (idx % 8)) + (Math.floor(idx / 8) + 1);
  }
  function squareToIndex(sq) {
    return (sq.charCodeAt(1) - 49) * 8 + (sq.charCodeAt(0) - 97);
  }

  // FEN -> board-объект формата партии
  function boardFromFen(fen) {
    const c = new Chess(fen);
    const parts = fen.trim().split(' ');
    const rows = c.board(); // 8x8, от 8-го ранга к 1-му
    const squares = Array(64).fill(null);
    for (let r = 0; r < 8; r++) {
      for (let f = 0; f < 8; f++) {
        const p = rows[r][f];
        if (p) squares[(7 - r) * 8 + f] = [p.type.toUpperCase(), p.color];
      }
    }
    const castling = { wK: false, wQ: false, bK: false, bQ: false };
    if (parts[2] && parts[2] !== '-') {
      castling.wK = parts[2].includes('K');
      castling.wQ = parts[2].includes('Q');
      castling.bK = parts[2].includes('k');
      castling.bQ = parts[2].includes('q');
    }
    return {
      squares,
      turn: c.turn(),
      castling,
      epSquare: parts[3] && parts[3] !== '-' ? squareToIndex(parts[3]) : -1,
      _fen: c.fen(),
    };
  }

  // board-объект -> FEN (фолбэк для объектов без _fen)
  function fenFromBoard(b) {
    let placement = '';
    for (let r = 7; r >= 0; r--) {
      let empty = 0;
      for (let f = 0; f < 8; f++) {
        const p = b.squares[r * 8 + f];
        if (!p) { empty++; continue; }
        if (empty) { placement += empty; empty = 0; }
        placement += p[1] === 'w' ? p[0] : p[0].toLowerCase();
      }
      if (empty) placement += empty;
      if (r > 0) placement += '/';
    }
    let cas = '';
    if (b.castling) {
      if (b.castling.wK) cas += 'K';
      if (b.castling.wQ) cas += 'Q';
      if (b.castling.bK) cas += 'k';
      if (b.castling.bQ) cas += 'q';
    }
    return placement + ' ' + (b.turn || 'w') + ' ' + (cas || '-') + ' '
      + (b.epSquare >= 0 ? indexToSquare(b.epSquare) : '-') + ' 0 1';
  }

  function makeChess(b) {
    try { return new Chess(b._fen || fenFromBoard(b)); } catch (e) { return null; }
  }

  function cloneBoard(b) {
    return { squares: [...b.squares], turn: b.turn, castling: { ...b.castling }, epSquare: b.epSquare, _fen: b._fen };
  }

  function startBoard() {
    return boardFromFen(new Chess().fen());
  }

  // Поиск verbose-хода chess.js по формату партии
  function matchVerboseMove(c, b, move) {
    const fromSq = indexToSquare(move.from);
    const toSq = indexToSquare(move.to);
    const all = c.moves({ square: fromSq, verbose: true }).filter(m => m.to === toSq);
    if (!all.length) return null;
    if (move.promotion) {
      const promo = String(move.promotion).toLowerCase();
      return all.find(m => m.promotion === promo) || null;
    }
    // Превращение без указания фигуры — ферзь
    return all.find(m => m.promotion === 'q') || all[0];
  }

  function verboseToGameMove(v) {
    return {
      from: squareToIndex(v.from),
      to: squareToIndex(v.to),
      promotion: v.promotion ? v.promotion.toUpperCase() : undefined,
      castle: v.flags.includes('k') ? 'K' : v.flags.includes('q') ? 'Q' : undefined,
      ep: v.flags.includes('e') || undefined,
    };
  }

  function isLegalMove(board, move) {
    if (!move || !Number.isInteger(move.from) || !Number.isInteger(move.to)) return false;
    const piece = board.squares[move.from];
    if (!piece || piece[1] !== board.turn) return false;
    const c = makeChess(board);
    if (!c) return false;
    return matchVerboseMove(c, board, move) != null;
  }

  // Возвращает нормализованный ход (с флагами castle/ep/promotion)
  // либо исходный move, если совпадение не нашлось.
  function findMove(board, move) {
    const c = makeChess(board);
    if (!c) return move;
    const v = matchVerboseMove(c, board, move);
    return v ? verboseToGameMove(v) : move;
  }

  function applyMove(board, move) {
    const c = makeChess(board);
    if (!c) return cloneBoard(board);
    const v = matchVerboseMove(c, board, move);
    if (!v) return cloneBoard(board);
    c.move({ from: indexToSquare(move.from), to: indexToSquare(move.to), promotion: v.promotion || undefined });
    return boardFromFen(c.fen());
  }

  // Реплей партии с нуля средствами chess.js: корректно обрабатывает
  // рокировки, взятия на проходе, превращения, счётчики полуходов.
  function replayChess(moves) {
    const c = new Chess();
    for (const move of (moves || [])) {
      try {
        const promo = move.promotion ? String(move.promotion).toLowerCase() : undefined;
        c.move({ from: indexToSquare(move.from), to: indexToSquare(move.to), promotion: promo });
      } catch (e) {
        try {
          c.move({ from: indexToSquare(move.from), to: indexToSquare(move.to), promotion: 'q' });
        } catch (e2) {
          console.warn('[serverChess] replay: ход не применился:', move && move.from, '->', move && move.to, e2.message);
          break;
        }
      }
    }
    return c;
  }

  function rebuildBoard(moves) {
    return boardFromFen(replayChess(moves).fen());
  }

  function hasAnyLegalMove(board, color) {
    const c = makeChess(board);
    if (!c) return false;
    if (color === board.turn) return c.moves().length > 0;
    // Редкий случай: спрашивают про цвет, который сейчас не ходит —
    // пересобираем позицию с нужной очередью хода.
    try {
      const fen = (board._fen || fenFromBoard(board)).split(' ');
      fen[1] = color;
      return new Chess(fen.join(' ')).moves().length > 0;
    } catch (e) { return false; }
  }

  function isCheckmate(board) {
    const c = makeChess(board);
    return c ? c.isCheckmate() : false;
  }

  function isStalemate(board) {
    const c = makeChess(board);
    return c ? c.isStalemate() : false;
  }

  // Аргумент — массив squares (как в старом API: isInsufficientMaterial(board.squares))
  function isInsufficientMaterial(squares) {
    const probe = (turn) => {
      try {
        const fen = fenFromBoard({ squares, turn, castling: { wK: false, wQ: false, bK: false, bQ: false }, epSquare: -1 });
        return new Chess(fen).isInsufficientMaterial();
      } catch (e) { return null; }
    };
    const r = probe('w');
    if (r !== null) return r;
    const r2 = probe('b');
    if (r2 !== null) return r2;
    // Совсем экзотический случай (нет королей) — позиция невалидна,
    // недостаток материала не заявляем.
    return false;
  }

  // Троекратное повторение и правило 50 ходов — по полной истории ходов:
  // chess.js сам ведёт счёт повторений позиций и счётчик полуходов.
  function isThreefoldRepetition(moves) {
    try { return replayChess(moves).isThreefoldRepetition(); } catch (e) { return false; }
  }

  function isFiftyMoveRule(moves) {
    try { return replayChess(moves).isDrawByFiftyMoves(); } catch (e) { return false; }
  }

  return { startBoard, isLegalMove, applyMove, cloneBoard, rebuildBoard, findMove, isCheckmate, isStalemate, hasAnyLegalMove, isInsufficientMaterial, isThreefoldRepetition, isFiftyMoveRule };
})();


// Экспорт дополняется через Object.assign (а не перезаписывается), потому что
// tournament.service.js захватывает module.exports этого модуля В МОМЕНТ
// циклического require на этапе загрузки — перезапись здесь оставила бы там
// пустой объект и сломала бы все обращения к gameService.* из турнирного сервиса.
Object.assign(module.exports, {
  activeGames,
  tournamentGames,
  liveClock,
  hasFullMove,
  endGameAuthoritative,
  recordGame,
  calcNewRatings,
  updateStats,
  updateStatsTx,
  startGame,
  rematchPool,
  REMATCH_OFFER_TTL,
  isUserInGame,
  sendHeadToHead,
  markUserInGame,
  onSocketDisconnect,
  presencePayload,
  CLAIM_VICTORY_AFTER_MS,
  FRIENDLY_FIRST_MOVE_TIMEOUT,
  serverChess,
});
// sockets/games.js — геймплей: ходы, финалы, сдача, ничьи, чат партии
const {
  io,
  activeGames,
  pendingChallenges,
  isUserInGame,
  sendHeadToHead,
  presencePayload,
  CLAIM_VICTORY_AFTER_MS,
  rematchPool,
  startGame,
  endGameAuthoritative,
  findSocketByUsername,
  emitToAdmins,
  FIRST_MOVE_TIMEOUT,
  liveClock,
  serverChess,
} = require('../core');

const { publicChallenges } = require('./challenges');

// Предложение ничьей живёт 30 секунд и гаснет после любого хода.
const DRAW_OFFER_TTL_MS = 30 * 1000;
// Живой игрок (даже с премувами в пуле) не делает больше этого числа
// полуходов за окно — всё сверх этого автоматический спам ботами.
const MOVE_BURST_LIMIT = 40;
const MOVE_BURST_WINDOW_MS = 10 * 1000;

module.exports = function registerGames(socket) {
  socket.on('rejoin_game', ({ gameId }) => {
    if (!socket.username) return;
    const game = activeGames.get(gameId);
    if (!game || (game.white !== socket.username && game.black !== socket.username)) return;
    game._board = serverChess.rebuildBoard(game.moves);
    // Часы отдаём как серверный liveClock на момент ответа + lastMoveAt/serverAt,
    // иначе после реконнекта клиент рисует «заледеневшие» значения из прошлого хода.
    const live = liveClock(game, Date.now());
    socket.emit('rejoin_ack', {
      gameId, moves: game.moves, turn: game.turn,
      whiteTime: live.whiteTime, blackTime: live.blackTime,
      lastMoveAt: game.lastMoveAt, serverAt: Date.now(),
      firstMoveDeadline: game.firstMoveDeadline || null,
      chatMessages: game.chatMessages || [],
    });
    // Присутствие: этот сокет теперь «сидит» в партии; если игрок числился ушедшим —
    // возвращаем его и говорим сопернику; самому присланному — текущий статус соперника.
    if (!socket._gameIds) socket._gameIds = new Set();
    socket._gameIds.add(gameId);
    const myColor  = game.white === socket.username ? 'white' : 'black';
    const oppColor = myColor === 'white' ? 'black' : 'white';
    if (game._away && game._away[myColor]) {
      delete game._away[myColor];
      const oppSock = findSocketByUsername(game[oppColor]);
      if (oppSock) oppSock.emit('opponent_presence', { gameId, online: true });
    }
    socket.emit('opponent_presence', presencePayload(gameId, game, oppColor));
    sendHeadToHead(game, socket);   // счёт личных встреч для плашки под доской
  });

  socket.on('make_move', async ({ gameId, move }) => {
    if (!socket.username) return;
    const game = activeGames.get(gameId);
    if (!game) { socket.emit('error', 'Партия не найдена (возможно, уже завершилась)'); return; }
    if (typeof move !== 'object' || move === null || typeof move.from !== 'number' || typeof move.to !== 'number'
        || move.from < 0 || move.from > 63 || move.to < 0 || move.to > 63) {
      socket.emit('move_rejected', { gameId, reason: 'invalid' });
      return;
    }
    // Превращение: клиент (ChessEngine.verboseToMove) шлёт фигуру в ВЕРХНЕМ
    // регистре ('Q'/'R'/'B'/'N'), chess.js на сервере ожидает строчную ('q').
    // Нормализуем ДО проверки — иначе любое превращение отбрасывалось как
    // invalid, даже не дойдя до проверки легальности.
    if (move.promotion != null) {
      move.promotion = String(move.promotion).toLowerCase();
      if (!['q', 'r', 'b', 'n'].includes(move.promotion)) {
        socket.emit('move_rejected', { gameId, reason: 'invalid' });
        return;
      }
    }
    if (game.white !== socket.username && game.black !== socket.username) return;
    const pc = game.white === socket.username ? 'white' : 'black';
    // Анти-спам: ограничиваем частоту полуходов одного игрока. Премув-цепочки
    // укладываются в лимит с запасом, а вот бот-флуд ходами серверную шахматную
    // валидацию больше не может использовать как бесплатный CPU-load.
    if (!game._moveTimes) game._moveTimes = { white: [], black: [] };
    const burst = game._moveTimes[pc];
    const nowBurst = Date.now();
    burst.push(nowBurst);
    while (burst.length && nowBurst - burst[0] > MOVE_BURST_WINDOW_MS) burst.shift();
    if (burst.length > MOVE_BURST_LIMIT) {
      socket.emit('move_rejected', { gameId, reason: 'rate' });
      return;
    }
    if (game.turn !== pc) {
      socket.emit('move_rejected', {
        gameId, reason: 'not-your-turn',
        moves: game.moves, whiteTime: game.whiteTime, blackTime: game.blackTime, lastMoveAt: game.lastMoveAt,
      });
      return;
    }
    // Авторитарные часы: ход проверяется против реального остатка времени
    // ДО применения. Раньше ход, пришедший между тиками, принимался уже
    // после просрочки, а формула Math.max(0, остаток - elapsed + inc)
    // начисляла просрочившему инкремент и позволяла играть дальше.
    const now = Date.now();
    if (game.firstMoveDeadline && game.moves.length < 2 && now > game.firstMoveDeadline) {
      const winner = game.moves.length === 0 ? 'black' : 'white';
      await endGameAuthoritative(gameId, game, winner, 'timeout_firstmove');
      return;
    }
    if (!(game.firstMoveDeadline && game.moves.length < 2) &&
        game.lastMoveAt !== null && game.whiteTime !== undefined) {
      const elapsed = (now - game.lastMoveAt) / 1000;
      const rem = (pc === 'white' ? game.whiteTime : game.blackTime) - elapsed;
      if (rem <= 0) {
        // Флаг уже упал: ход не принимается, партию завершает сервер.
        if (pc === 'white') game.whiteTime = 0; else game.blackTime = 0;
        await endGameAuthoritative(gameId, game, pc === 'white' ? 'black' : 'white', 'timeout');
        return;
      }
      // Инкремент начисляется только непросрочившему: сначала списываем
      // потраченное, прибавка не может вытянуть время из нуля.
      const inc = (game.berserk && game.berserk[pc]) ? 0 : (game.tcIncrement || 0);
      if (pc === 'white') game.whiteTime = rem + inc;
      else                game.blackTime = rem + inc;
    }
    if (game._board) {
      const moveObj = { from: move.from, to: move.to, promotion: move.promotion || null };
      if (!serverChess.isLegalMove(game._board, moveObj)) {
        const rebuilt = serverChess.rebuildBoard(game.moves);
        if (!serverChess.isLegalMove(rebuilt, moveObj)) {
          socket.emit('move_rejected', {
            gameId, reason: 'illegal-move',
            moves: game.moves, whiteTime: game.whiteTime, blackTime: game.blackTime, lastMoveAt: game.lastMoveAt,
          });
          return;
        }
        game._board = rebuilt;
        console.warn(`[make_move] Ресинхронизация доски для игры ${gameId} (игрок: ${socket.username})`);
      }
      try { const found = serverChess.findMove(game._board, moveObj); game._board = serverChess.applyMove(game._board, found); } catch (e) { console.warn('[make_move] applyMove error:', e); }
    }
    // Любой ход гасит предложение ничьей (как на lichess)
    if (game._drawOffer) game._drawOffer = null;
    if (!game._acMoveTimes)  game._acMoveTimes = { white: [], black: [] };
    if (!game._acSuspect)    game._acSuspect   = { white: 0, black: 0 };
    if (game._acLastMoveAt && game.moves.length > 4) {
      const moveMs = now - game._acLastMoveAt;
      const times = game._acMoveTimes[pc]; times.push(moveMs); if (times.length > 20) times.shift();
      if (times.length >= 10) {
        const avg = times.reduce((a, b) => a + b, 0) / times.length;
        if (avg < 900 && times.every(t => t < 1200)) {
          game._acSuspect[pc]++;
          if (game._acSuspect[pc] >= 3) {
            emitToAdmins('anticheat_alert', { username: socket.username, gameId, avgMs: Math.round(avg), suspectLevel: game._acSuspect[pc], message: `🚨 Возможный движок: ${socket.username} (avg ${Math.round(avg)}ms/ход)` }).catch(() => {});
          }
        } else if (avg > 3000) { game._acSuspect[pc] = Math.max(0, game._acSuspect[pc] - 1); }
      }
    }
    game._acLastMoveAt = now;
    game.lastMoveAt = now;
    game.moves.push(move); game.turn = game.turn === 'white' ? 'black' : 'white'; game.lastActivity = now;
    if (game.moveCounts) game.moveCounts[pc] = (game.moveCounts[pc] || 0) + 1;
    if (game.firstMoveDeadline) {
      if (game.moves.length === 1) {
        // Белые сделали первый ход — даём чёрным отдельные 20 сек на их первый ход
        game.firstMoveDeadline = now + FIRST_MOVE_TIMEOUT;
      } else if (game.moves.length === 2) {
        // Чёрные тоже сходили первый раз — таймер первого хода больше не нужен
        game.firstMoveDeadline = null;
      }
    }
    const other = findSocketByUsername(pc === 'white' ? game.black : game.white);
    const timePayload = { move, gameId, whiteTime: game.whiteTime, blackTime: game.blackTime, serverAt: now, firstMoveDeadline: game.firstMoveDeadline };
    socket.emit('move_confirmed', timePayload);
    if (other) other.emit('opponent_move', timePayload);
    // ChessHome TV: ход уходит зрителям, если партия сейчас в топ-3
    try { require('../tv').onMove(game); } catch (e) { console.error('[tv] onMove:', e.message); }
    // Серверная проверка мата/пата сразу после хода: при обрыве связи у
    // клиента в момент мата партия иначе висит до падения флага.
    if (game._board) {
      if (serverChess.isCheckmate(game._board)) {
        await endGameAuthoritative(gameId, game, pc, 'checkmate');
        return;
      }
      if (serverChess.isStalemate(game._board)) {
        await endGameAuthoritative(gameId, game, 'draw', 'stalemate');
        return;
      }
    }
  });

  socket.on('game_over', async ({ gameId, result, reason, accuracy }) => {
    if (!socket.username) return;
    const game = activeGames.get(gameId); if (!game) return;
    // Игрок должен быть участником этой партии, чтобы вообще заявлять об её завершении
    if (socket.username !== game.white && socket.username !== game.black) return;

    if (reason === 'timeout' || reason === 'flag') {
      socket.emit('error', 'Таймаут определяется сервером');
      return;
    }

    const ALLOWED_REASONS = ['checkmate', 'stalemate', 'threefold-repetition', 'fifty-move', 'insufficient-material'];
    if (!ALLOWED_REASONS.includes(reason)) { socket.emit('error', 'Недопустимая причина завершения'); return; }

    const norm = result === 'w' ? 'white' : result === 'b' ? 'black' : result;
    if (norm !== 'white' && norm !== 'black' && norm !== 'draw') return;

    // Мат/пат — проверяем по реальной позиции на сервере, а не
    // просто принимаем то, что прислал клиент.
    if (reason === 'checkmate' || reason === 'stalemate') {
      const board = game._board || serverChess.rebuildBoard(game.moves);
      const boardTurnColor = board.turn === 'w' ? 'white' : 'black';
      if (reason === 'checkmate') {
        if (!serverChess.isCheckmate(board)) { socket.emit('error', 'Мат не подтверждён сервером'); return; }
        const expectedWinner = boardTurnColor === 'white' ? 'black' : 'white';
        if (norm !== expectedWinner) { socket.emit('error', 'Некорректный результат мата'); return; }
      } else {
        if (!serverChess.isStalemate(board)) { socket.emit('error', 'Пат не подтверждён сервером'); return; }
        if (norm !== 'draw') { socket.emit('error', 'Некорректный результат пата'); return; }
      }
    }

    // Ничьи по правилам (50 ходов / недостаток материала / троекратное
    // повторение позиции) — тоже перепроверяем по истории ходов, а не
    // просто верим клиенту.
    if (reason === 'threefold-repetition' || reason === 'fifty-move' || reason === 'insufficient-material') {
      if (norm !== 'draw') { socket.emit('error', 'Некорректный результат ничьей'); return; }
      if (reason === 'threefold-repetition' && !serverChess.isThreefoldRepetition(game.moves)) {
        socket.emit('error', 'Повторение позиции не подтверждено сервером'); return;
      }
      if (reason === 'fifty-move' && !serverChess.isFiftyMoveRule(game.moves)) {
        socket.emit('error', 'Правило 50 ходов не подтверждено сервером'); return;
      }
      if (reason === 'insufficient-material') {
        const board = game._board || serverChess.rebuildBoard(game.moves);
        if (!serverChess.isInsufficientMaterial(board.squares)) {
          socket.emit('error', 'Недостаток материала не подтверждён сервером'); return;
        }
      }
    }

    // Удаляем сразу — чтобы второй клиент не мог вызвать game_over дважды на ту же игру.
    // Accuracy (F-65): значения приходят ОТ КЛИЕНТА и сервером не
    // пересчитываются — храним с явным признаком userReported, чтобы
    // потребитель данных (профиль/анализ) знал, что это заявка игрока.
    if (accuracy && typeof accuracy === 'object') {
      const safe = {};
      for (const key of ['white', 'black']) {
        const v = Number(accuracy[key]);
        if (Number.isFinite(v)) safe[key] = Math.max(0, Math.min(100, v));
      }
      if (Object.keys(safe).length) game.accuracy = { ...safe, userReported: true };
    }
    await endGameAuthoritative(gameId, game, norm, reason);
  });

  socket.on('resign', async ({ gameId }) => {
    if (!socket.username) return;
    const game = activeGames.get(gameId); if (!game) return;
    if (game.white !== socket.username && game.black !== socket.username) return;
    // (свой delete из карт + recordGame + updateStats + finishTournamentGame),
    // а передаёт всё в единую авторитарную точку endGameAuthoritative — как
    // уже делают game_over и серверный тик часов. Она защищена флагом
    // _finishing от гонки с параллельным resign/timeout/game_over и
    // гарантирует ровно один финал: одна запись в БД, один инкремент
    // статистики, одни очки турнира, одно broadcast game_ended.
    const winner = game.white === socket.username ? 'black' : 'white';
    await endGameAuthoritative(gameId, game, winner, 'resign');
  });

  socket.on('offer_draw', ({ gameId }) => {
    if (!socket.username) return;
    const game = activeGames.get(gameId); if (!game) return;
    if (game.white !== socket.username && game.black !== socket.username) return;
    const nowD = Date.now();
    if (socket._lastDrawOfferAt && nowD - socket._lastDrawOfferAt < 2000) {
      return socket.emit('error', 'Не так часто — подождите пару секунд');
    }
    socket._lastDrawOfferAt = nowD;
    // Запоминаем предложение НА СЕРВЕРЕ: раньше accept_draw принимался без
    // подтверждения того, что соперник вообще предлагал ничью, и любой
    // участник мог принудительно завершить проигранную партию ничьёй.
    game._drawOffer = { by: socket.username, at: nowD };
    const opp = game.white === socket.username ? game.black : game.white;
    const os = findSocketByUsername(opp); if (os) os.emit('draw_offered', { gameId, from: socket.username });
  });

  socket.on('accept_draw', async ({ gameId }) => {
    if (!socket.username) return;
    const game = activeGames.get(gameId); if (!game) return;
    if (game.white !== socket.username && game.black !== socket.username) return;
    // Принять можно ТОЛЬКО действующее предложение соперника (см. offer_draw).
    // Против подделки «согласия» и устаревших предложений.
    const offer = game._drawOffer;
    if (!offer || offer.by === socket.username || Date.now() - offer.at > DRAW_OFFER_TTL_MS) {
      return socket.emit('error', 'Нет действующего предложения ничьей');
    }
    game._drawOffer = null;
    // авторитарную точку endGameAuthoritative (см. resign выше).
    await endGameAuthoritative(gameId, game, 'draw', 'agreement');
  });

  socket.on('game_chat', ({ gameId, message }) => {
    if (!socket.username) return socket.emit('error', 'Сначала войдите в аккаунт');
    const game = activeGames.get(gameId);
    if (!game) return socket.emit('error', 'Партия не найдена (чат недоступен)');
    if (game.white !== socket.username && game.black !== socket.username) return;
    const text = (typeof message === 'string' ? message : '').trim().slice(0, 300); if (!text) return;
    // Единые правила с глобальным чатом: теневой бан (сообщение уходит только
    // автору и админам) и мьют чата — раньше игровой чат их обходил.
    const _lowName = socket.username.toLowerCase();
    if (global.chatBans) {
      const unbanAt = global.chatBans.get(_lowName);
      if (unbanAt && unbanAt > Date.now()) {
        return socket.emit('error', 'Вы забанены в чате. Читайте правила платформы.');
      }
    }
    const moderation = require('../moderation');
    const shadowBanned = moderation.isUserShadowBanned && moderation.isUserShadowBanned(socket.username);
    const msg = { from: socket.username, message: text, gameId, ts: Date.now() };
    if (!game.chatMessages) game.chatMessages = [];
    game.chatMessages.push(msg);
    if (game.chatMessages.length > 100) game.chatMessages.shift();
    if (shadowBanned) {
      // Теневой бан: доставляем только самому автору.
      socket.emit('game_chat', msg);
      return;
    }
    // Эхо отправителю не нужно — клиент рисует своё сообщение оптимистично.
    const os = findSocketByUsername(game.white === socket.username ? game.black : game.white);
    if (os) os.emit('game_chat', msg);
  });

  // Соперник вышел из партии — через CLAIM_VICTORY_AFTER_MS после ухода можно объявить победу.
  socket.on('claim_victory', async ({ gameId } = {}) => {
    if (!socket.username || typeof gameId !== 'string') return;
    const game = activeGames.get(gameId); if (!game) return;
    if (game.white !== socket.username && game.black !== socket.username) return;
    const mine = game.white === socket.username ? 'white' : 'black';
    const theirs = mine === 'white' ? 'black' : 'white';
    const since = game._away && game._away[theirs];
    if (!since) return socket.emit('error', 'Соперник в игре — победу объявить нельзя');
    const wait = since + CLAIM_VICTORY_AFTER_MS - Date.now();
    if (wait > 0) return socket.emit('error', 'Подождите ещё ' + Math.ceil(wait / 1000) + ' с');
    await endGameAuthoritative(gameId, game, mine, 'abandoned');
  });

  // ── Реванш ──────────────────────────────────────────────────────────────
  // После завершения обычной партии (см. rematchPool в game.service.js) любой
  // из игроков может предложить реванш. Второй получает 'rematch_offered' и
  // принимает или отклоняет. При согласии стартует новая партия с тем же
  // контролем времени и той же рейтинговостью, цвета меняются местами; клиенты
  // получают обычное событие 'game_start'.
  const getRematch = (gameId) => {
    if (typeof gameId !== 'string') return null;
    const r = rematchPool.get(gameId);
    if (!r) { socket.emit('rematch_unavailable', { gameId, reason: 'closed' }); return null; }
    if (r.expiresAt <= Date.now()) { rematchPool.delete(gameId); socket.emit('rematch_unavailable', { gameId, reason: 'closed' }); return null; }
    if (r.white !== socket.username && r.black !== socket.username) return null;
    return r;
  };

  const startRematch = (gameId, r) => {
    const ws = findSocketByUsername(r.white);
    const bs = findSocketByUsername(r.black);
    const fail = (reason) => {
      rematchPool.delete(gameId);
      [ws, bs].forEach(s => s?.emit('rematch_unavailable', { gameId, reason }));
    };
    if (!ws || !bs) return fail('offline');
    if (isUserInGame(r.white) || isUserInGame(r.black)) return fail('busy');
    rematchPool.delete(gameId);
    // Открытые вызовы обоих игроков в лобби больше не актуальны — убираем,
    // чтобы их не приняли, пока игроки заняты реваншем.
    let dropped = false;
    for (let i = pendingChallenges.length - 1; i >= 0; i--) {
      if (pendingChallenges[i].from === r.white || pendingChallenges[i].from === r.black) { pendingChallenges.splice(i, 1); dropped = true; }
    }
    if (dropped) io.emit('challenges_update', publicChallenges());
    // Цвета меняются: прежние чёрные играют белыми (startGame: challenge.from получает challenge.color).
    startGame({ username: r.white }, { from: r.black, color: 'white', timeControl: r.timeControl, rated: r.rated });
  };

  socket.on('rematch_offer', ({ gameId } = {}) => {
    if (!socket.username) return;
    const r = getRematch(gameId); if (!r) return;
    const opp = r.white === socket.username ? r.black : r.white;
    if (r.offerBy === opp) return startRematch(gameId, r);   // оба нажали — стартуем сразу
    if (r.offerBy === socket.username) return;                // уже отправлено
    const os = findSocketByUsername(opp);
    if (!os) { socket.emit('rematch_unavailable', { gameId, reason: 'offline' }); return; }
    r.offerBy = socket.username;
    socket.emit('rematch_sent', { gameId });
    os.emit('rematch_offered', { gameId, from: socket.username });
  });

  socket.on('rematch_accept', ({ gameId } = {}) => {
    if (!socket.username) return;
    const r = getRematch(gameId); if (!r) return;
    const opp = r.white === socket.username ? r.black : r.white;
    if (r.offerBy !== opp) return;                            // принимать можно только чужое предложение
    startRematch(gameId, r);
  });

  socket.on('rematch_decline', ({ gameId } = {}) => {
    if (!socket.username) return;
    const r = getRematch(gameId); if (!r) return;
    const opp = r.white === socket.username ? r.black : r.white;
    if (r.offerBy !== opp) return;
    rematchPool.delete(gameId);                               // после отказа реванш по этой партии закрыт
    findSocketByUsername(opp)?.emit('rematch_declined', { gameId, by: socket.username });
  });

  socket.on('rematch_cancel', ({ gameId } = {}) => {
    if (!socket.username) return;
    const r = getRematch(gameId); if (!r) return;
    if (r.offerBy !== socket.username) return;
    r.offerBy = null;
    const opp = r.white === socket.username ? r.black : r.white;
    findSocketByUsername(opp)?.emit('rematch_cancelled', { gameId });
  });
}
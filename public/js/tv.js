// ChessHome TV — клиент.
// Серверная часть: server/tv.js. События:
//   → tv_join, tv_focus {gameId}, tv_chat {gameId, message}, tv_leave
//   ← tv_top {games, viewers}, tv_move, tv_end, tv_viewers, tv_chat_history, tv_chat, tv_chat_locked
// Требует: /socket.io/socket.io.js, /js/pieces.js (PIECE_IMGS — необязательно, есть запасной путь).
(function () {
  'use strict';

  const $ = (id) => document.getElementById(id);

  // ── утилиты ───────────────────────────────────────────────────────────────
  const FILES = 'abcdefgh';

  function pieceSrc(key) {
    try { if (typeof PIECE_IMGS !== 'undefined' && PIECE_IMGS[key]) return PIECE_IMGS[key]; } catch (e) { /* нет pieces.js */ }
    return '/img/pieces/' + key + '.svg';
  }

  function plural(n, forms) {           // ['зритель','зрителя','зрителей']
    const a = Math.abs(n) % 100, b = a % 10;
    if (a > 10 && a < 20) return forms[2];
    if (b > 1 && b < 5) return forms[1];
    if (b === 1) return forms[0];
    return forms[2];
  }

  function parseFen(fen) {
    const out = new Array(64).fill('');
    if (!fen) return out;
    const rows = String(fen).split(' ')[0].split('/');
    for (let i = 0; i < 8 && i < rows.length; i++) {
      const r = 7 - i;
      let f = 0;
      for (const ch of rows[i]) {
        if (ch >= '1' && ch <= '8') { f += Number(ch); continue; }
        out[r * 8 + f] = (ch === ch.toUpperCase() ? 'w' : 'b') + ch.toUpperCase();
        f++;
      }
    }
    return out;
  }

  function fmtClock(sec) {
    if (sec == null) return '--:--';
    if (sec < 10) return '0:0' + (Math.floor(sec * 10) / 10).toFixed(1);
    const s = Math.ceil(sec);
    const m = Math.floor(s / 60), r = s % 60;
    return m + ':' + (r < 10 ? '0' : '') + r;
  }

  function tcInfo(tc) {
    if (!tc) return { label: '—', cat: '' };
    const [b, i] = String(tc).split('+');
    const base = b.endsWith('s') ? (parseInt(b, 10) || 15) : (parseFloat(b) || 10) * 60;
    const inc = Number(i) || 0;
    const est = base + 40 * inc;
    const cat = est < 180 ? 'Пуля' : est < 480 ? 'Блиц' : est < 1500 ? 'Рапид' : 'Классика';
    return { label: b + '+' + inc, cat };
  }

  const RESULT_TXT = { white: '1–0', black: '0–1', draw: '½–½' };
  function reasonText(result, reason) {
    const loser = result === 'white' ? 'Чёрные' : 'Белые';
    const winner = result === 'white' ? 'белые' : 'чёрные';
    switch (reason) {
      case 'checkmate':              return 'Мат — победили ' + winner;
      case 'resign':                 return loser + ' сдались';
      case 'timeout':                return loser + ': время вышло';
      case 'timeout_firstmove':      return loser + ' не сделали первый ход';
      case 'abandoned':              return loser + ' покинули партию';
      case 'stalemate':              return 'Пат';
      case 'agreement':              return 'Ничья по соглашению';
      case 'threefold-repetition':   return 'Троекратное повторение';
      case 'fifty-move':             return 'Правило 50 ходов';
      case 'insufficient-material':  return 'Недостаточно материала';
      default:                       return result === 'draw' ? 'Ничья' : 'Победили ' + winner;
    }
  }

  // ── доска ─────────────────────────────────────────────────────────────────
  class Board {
    constructor(el, opts) {
      this.el = el;
      this.coords = !!(opts && opts.coords);
      this.flipped = false;
      this.pieces = new Array(64).fill('');
      this.last = null;
      this.cells = [];
      el.classList.add('tvp-board');
      el.textContent = '';
      for (let i = 0; i < 64; i++) {
        const c = document.createElement('div');
        c.className = 'tvp-sq';
        const img = document.createElement('img');
        img.alt = ''; img.draggable = false; img.hidden = true;
        c.appendChild(img);
        el.appendChild(c);
        this.cells.push({ c, img, key: '', cls: '', rEl: null, fEl: null, rTxt: '', fTxt: '' });
      }
      this.draw();
    }
    set(fen, last, flipped) {
      if (fen) this.pieces = parseFen(fen);
      this.last = last || null;
      if (flipped !== undefined) this.flipped = !!flipped;
      this.draw();
    }
    draw() {
      for (let i = 0; i < 64; i++) {
        const row = i >> 3, col = i & 7;
        const r = this.flipped ? row : 7 - row;
        const f = this.flipped ? 7 - col : col;
        const sq = r * 8 + f;
        const cell = this.cells[i];

        let cls = 'tvp-sq ' + ((r + f) % 2 !== 0 ? 'l' : 'd');
        if (this.last && (sq === this.last.from || sq === this.last.to)) cls += ' lm';
        if (cell.cls !== cls) { cell.c.className = cls; cell.cls = cls; }

        const key = this.pieces[sq];
        if (cell.key !== key) {
          cell.key = key;
          if (key) { cell.img.src = pieceSrc(key); cell.img.hidden = false; }
          else { cell.img.hidden = true; cell.img.removeAttribute('src'); }
        }

        if (this.coords) {
          this._co(cell, 'r', col === 0 ? String(r + 1) : '');
          this._co(cell, 'f', row === 7 ? FILES[f] : '');
        }
      }
    }
    _co(cell, kind, txt) {
      const elKey = kind + 'El', txtKey = kind + 'Txt';
      if (cell[txtKey] === txt) return;
      cell[txtKey] = txt;
      if (!txt) { if (cell[elKey]) cell[elKey].textContent = ''; return; }
      if (!cell[elKey]) {
        const s = document.createElement('span');
        s.className = 'tvp-co ' + kind;
        cell.c.appendChild(s);
        cell[elKey] = s;
      }
      cell[elKey].textContent = txt;
    }
  }

  // ── состояние ─────────────────────────────────────────────────────────────
  const S = {
    socket: null,
    me: null,                  // ник авторизованного пользователя (null — гость)
    joined: false,
    focusSent: null,
    games: new Map(),          // id -> партия (снимок + recvAt + result)
    order: [],
    selected: null,
    flipped: false,
    viewers: { total: 0, games: {} },
    chatLocked: false,
    cards: new Map(),          // id -> { el, board, ... }
    mainBoard: null,
    authTimer: null,
    noteTimer: null,
    gotData: false,
  };

  // ── часы ──────────────────────────────────────────────────────────────────
  function clockNow(g, color) {
    const base = color === 'w' ? g.whiteTime : g.blackTime;
    if (base == null) return null;
    const mover = color === 'w' ? 'white' : 'black';
    if (g.running && !g.result && g.turn === mover) {
      return Math.max(0, base - (performance.now() - g.recvAt) / 1000);
    }
    return base;
  }

  function paintClock(el, g, color) {
    const v = clockNow(g, color);
    const txt = fmtClock(v);
    if (el._t !== txt) { el.textContent = txt; el._t = txt; }
    const active = !!(g.running && !g.result && g.turn === (color === 'w' ? 'white' : 'black'));
    const low = active && v != null && v < 10;
    const cls = (el.dataset.base || '') + (active ? ' active' : '') + (low ? ' low' : '');
    if (el._c !== cls) { el.className = cls; el._c = cls; }
  }

  function tickClocks() {
    for (const [id, v] of S.cards) {
      const g = S.games.get(id);
      if (!g) continue;
      paintClock(v.ckW, g, 'w');
      paintClock(v.ckB, g, 'b');
    }
    const g = S.games.get(S.selected);
    if (g) {
      paintClock(strip('top').clock, g, strip('top').el.dataset.c);
      paintClock(strip('bot').clock, g, strip('bot').el.dataset.c);
    }
  }

  // ── карточки партий ───────────────────────────────────────────────────────
  function makeCard(id) {
    const el = document.createElement('div');
    el.className = 'tvp-card';
    el.tabIndex = 0;
    el.setAttribute('role', 'button');
    el.dataset.id = id;
    el.innerHTML =
      '<div class="tvp-card-board"></div>' +
      '<div class="tvp-card-info">' +
        '<div>' +
          '<div class="tvp-card-row" data-c="b"><span class="dot b"></span><span class="nm"></span><span class="rt"></span><span class="ck" data-base="ck">--:--</span></div>' +
          '<div class="tvp-card-row" data-c="w" style="margin-top:5px"><span class="dot w"></span><span class="nm"></span><span class="rt"></span><span class="ck" data-base="ck">--:--</span></div>' +
        '</div>' +
        '<div class="tvp-card-foot"><span class="tc"></span><span class="vw"></span><span class="res"></span><span class="air">● В эфире</span></div>' +
      '</div>';
    const rowB = el.querySelector('[data-c="b"]'), rowW = el.querySelector('[data-c="w"]');
    const view = {
      el,
      board: new Board(el.querySelector('.tvp-card-board')),
      nmB: rowB.querySelector('.nm'), rtB: rowB.querySelector('.rt'), ckB: rowB.querySelector('.ck'),
      nmW: rowW.querySelector('.nm'), rtW: rowW.querySelector('.rt'), ckW: rowW.querySelector('.ck'),
      tc: el.querySelector('.tc'), vw: el.querySelector('.vw'), res: el.querySelector('.res'),
    };
    el.addEventListener('click', () => select(id, true));
    el.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); select(id, true); }
    });
    return view;
  }

  function paintCard(g) {
    const v = S.cards.get(g.id);
    if (!v) return;
    v.board.set(g.fen, g.last, false);
    v.nmW.textContent = g.white; v.rtW.textContent = g.whiteRating;
    v.nmB.textContent = g.black; v.rtB.textContent = g.blackRating;
    const info = tcInfo(g.timeControl);
    v.tc.textContent = '⏱ ' + info.label + (info.cat ? ' · ' + info.cat : '') + (g.tournamentId ? ' · 🏆' : '');
    const n = S.viewers.games[g.id] || 0;
    v.vw.textContent = '👁 ' + n;
    v.res.textContent = g.result ? (RESULT_TXT[g.result.result] || '') : '';
    v.el.classList.toggle('sel', g.id === S.selected);
    paintClock(v.ckW, g, 'w');
    paintClock(v.ckB, g, 'b');
  }

  function renderCards() {
    const box = $('tv-cards');
    // убрать исчезнувшие
    for (const [id, v] of [...S.cards]) {
      if (!S.games.has(id)) { v.el.remove(); S.cards.delete(id); }
    }
    // создать недостающие и расставить в порядке рейтинга
    for (const id of S.order) {
      let v = S.cards.get(id);
      if (!v) { v = makeCard(id); S.cards.set(id, v); }
      box.appendChild(v.el);               // appendChild переставляет уже существующие узлы
      paintCard(S.games.get(id));
    }
  }

  // ── главная доска ─────────────────────────────────────────────────────────
  const stripEls = {};
  function strip(pos) {
    if (!stripEls[pos]) {
      const el = $(pos === 'top' ? 'tv-strip-top' : 'tv-strip-bot');
      const clock = el.querySelector('.tvp-clock');
      clock.dataset.base = 'tvp-clock';
      stripEls[pos] = { el, dot: el.querySelector('.dot'), nm: el.querySelector('.nm'), rt: el.querySelector('.rt'), clock };
    }
    return stripEls[pos];
  }

  function paintStrip(pos, g, color) {
    const s = strip(pos);
    s.el.dataset.c = color;
    const name = color === 'w' ? g.white : g.black;
    const rating = color === 'w' ? g.whiteRating : g.blackRating;
    s.dot.className = 'dot ' + color;
    if (s.nm.textContent !== name) {
      s.nm.textContent = name;
      s.nm.href = '/profile/' + encodeURIComponent(name);
    }
    s.rt.textContent = '(' + rating + ')';
    paintClock(s.clock, g, color);
  }

  function renderMoves(g) {
    const box = $('tv-moves');
    box.textContent = '';
    if (!g.sans.length) {
      const n = document.createElement('span');
      n.className = 'none'; n.textContent = 'Ходов пока нет';
      box.appendChild(n);
      return;
    }
    const frag = document.createDocumentFragment();
    g.sans.forEach((san, i) => {
      if (i % 2 === 0) {
        const n = document.createElement('span');
        n.className = 'n'; n.textContent = (i / 2 + 1) + '.';
        frag.appendChild(n);
      }
      const m = document.createElement('span');
      m.className = 'm' + (i === g.sans.length - 1 ? ' cur' : '');
      m.textContent = san;
      frag.appendChild(m);
    });
    box.appendChild(frag);
    box.scrollLeft = box.scrollWidth;
  }

  function renderResult(g) {
    const box = $('tv-result');
    if (!g.result) { box.hidden = true; return; }
    box.hidden = false;
    box.querySelector('.r').textContent = RESULT_TXT[g.result.result] || '';
    box.querySelector('.s').textContent = reasonText(g.result.result, g.result.reason);
  }

  function renderMeta(g) {
    const info = tcInfo(g.timeControl);
    $('tv-meta-tc').textContent = '⏱ ' + info.label + (info.cat ? ' · ' + info.cat : '');
    $('tv-meta-kind').textContent = g.rated ? 'Рейтинговая' : 'Товарищеская';
    const tour = $('tv-meta-tour');
    if (g.tournamentId) { tour.hidden = false; tour.textContent = '🏆 ' + (g.tournamentName || 'Турнир'); }
    else tour.hidden = true;
    renderViewersMeta(g);
  }

  function renderViewersMeta(g) {
    const n = (g && S.viewers.games[g.id]) || 0;
    $('tv-meta-viewers').textContent = '👁 ' + n + ' ' + plural(n, ['зритель', 'зрителя', 'зрителей']) + ' у партии';
    $('tv-chat-sub').textContent = n ? n + ' в чате' : '';
  }

  function renderMain() {
    const g = S.games.get(S.selected);
    if (!g) return;
    if (!S.mainBoard) S.mainBoard = new Board($('tv-main-board'), { coords: true });
    S.mainBoard.set(g.fen, g.last, S.flipped);
    paintStrip('top', g, S.flipped ? 'w' : 'b');
    paintStrip('bot', g, S.flipped ? 'b' : 'w');
    renderMeta(g);
    renderMoves(g);
    renderResult(g);
  }

  // ── выбор партии ──────────────────────────────────────────────────────────
  function select(id, byUser) {
    if (!S.games.has(id)) return;
    const changed = S.selected !== id;
    S.selected = id;
    if (byUser) { try { sessionStorage.setItem('tv_sel', id); } catch (e) { /* ignore */ } }
    for (const [cid, v] of S.cards) v.el.classList.toggle('sel', cid === id);
    renderMain();
    if (changed) { resetChat(); sendFocus(); }
  }

  function sendFocus() {
    if (!S.socket || !S.joined || !S.selected) return;
    S.focusSent = S.selected;
    S.socket.emit('tv_focus', { gameId: S.selected });
  }

  function ensureSelection() {
    if (S.selected && S.games.has(S.selected)) return;
    let want = null;
    try { want = sessionStorage.getItem('tv_sel'); } catch (e) { /* ignore */ }
    S.selected = null;
    select(S.games.has(want) ? want : S.order[0], false);
  }

  // ── чат ───────────────────────────────────────────────────────────────────
  function resetChat() {
    S.chatLocked = false;
    const list = $('tv-chat-list');
    list.textContent = '';
    addHint('Загружаем чат…');
    updateChatInput();
  }

  function addHint(text) {
    const list = $('tv-chat-list');
    list.querySelectorAll('.hint').forEach(h => h.remove());
    const h = document.createElement('div');
    h.className = 'hint'; h.textContent = text;
    list.appendChild(h);
  }

  function nearBottom(el) { return el.scrollHeight - el.scrollTop - el.clientHeight < 70; }

  function appendMsg(m) {
    const list = $('tv-chat-list');
    const stick = nearBottom(list);
    list.querySelectorAll('.hint').forEach(h => h.remove());
    const row = document.createElement('div');
    row.className = 'tvp-msg' + (m.role === 'admin' ? ' admin' : '') + (S.me && m.username === S.me ? ' me' : '');
    if (m.vip) {
      const v = document.createElement('img');
      v.className = 'vip'; v.src = '/img/vip.png'; v.alt = 'VIP';
      row.appendChild(v);
    }
    const a = document.createElement('a');
    a.className = 'u'; a.target = '_blank'; a.rel = 'noopener';
    a.href = '/profile/' + encodeURIComponent(m.username);
    a.textContent = (m.emoji ? m.emoji + ' ' : '') + m.username;
    const t = document.createElement('span');
    t.textContent = m.message;
    row.appendChild(a); row.appendChild(t);
    list.appendChild(row);
    while (list.querySelectorAll('.tvp-msg').length > 150) list.querySelector('.tvp-msg').remove();
    if (stick) list.scrollTop = list.scrollHeight;
  }

  function onChatHistory(d) {
    if (!d || d.gameId !== S.selected) return;
    const list = $('tv-chat-list');
    list.textContent = '';
    S.chatLocked = false;
    if (!d.messages || !d.messages.length) addHint('Здесь пока тихо — напишите первым 👋');
    else d.messages.forEach(appendMsg);
    list.scrollTop = list.scrollHeight;
    updateChatInput();
  }

  function onChatLocked(d) {
    if (!d || d.gameId !== S.selected) return;
    S.chatLocked = true;
    $('tv-chat-list').textContent = '';
    addHint('Вы играете в этой партии, поэтому чат зрителей для вас скрыт. Так никто не сможет подсказывать вам ходы.');
    updateChatInput();
  }

  function updateChatInput() {
    const input = $('tv-chat-input'), btn = $('tv-chat-send');
    let ph = 'Написать сообщение…', off = false;
    if (!S.me) { ph = 'Войдите, чтобы писать в чат'; off = true; }
    else if (S.chatLocked) { ph = 'Вы играете в этой партии'; off = true; }
    else if (!S.socket || !S.socket.connected) { ph = 'Нет соединения…'; off = true; }
    input.placeholder = ph;
    input.disabled = off;
    btn.disabled = off;
  }

  function chatNote(text) {
    const n = $('tv-chat-note');
    n.textContent = text;
    clearTimeout(S.noteTimer);
    S.noteTimer = setTimeout(() => { n.textContent = ''; }, 4500);
  }

  function sendChat(e) {
    e.preventDefault();
    const input = $('tv-chat-input');
    const text = input.value.trim();
    if (!text || input.disabled || !S.selected || !S.socket) return;
    S.socket.emit('tv_chat', { gameId: S.selected, message: text });
    input.value = '';
  }

  // ── события сервера ───────────────────────────────────────────────────────
  function applyViewers(v) {
    if (!v) return;
    S.viewers = { total: v.total || 0, games: v.games || {} };
    $('tv-total').textContent = S.viewers.total;
    $('tv-total-label').textContent = plural(S.viewers.total, ['зритель', 'зрителя', 'зрителей']);
    for (const g of S.games.values()) {
      const c = S.cards.get(g.id);
      if (c) c.vw.textContent = '👁 ' + (S.viewers.games[g.id] || 0);
    }
    renderViewersMeta(S.games.get(S.selected));
  }

  function showState(which) {                  // loading | empty | error | live
    $('tv-loading').hidden = which !== 'loading';
    $('tv-empty').hidden = which !== 'empty';
    $('tv-error').hidden = which !== 'error';
    $('tv-layout').hidden = which !== 'live';
  }

  function onTop(payload) {
    S.gotData = true;
    const incoming = (payload && payload.games) || [];
    const ids = new Set(incoming.map(g => g.id));
    for (const id of [...S.games.keys()]) if (!ids.has(id)) S.games.delete(id);
    for (const snap of incoming) {
      const old = S.games.get(snap.id);
      S.games.set(snap.id, Object.assign({}, snap, { recvAt: performance.now(), result: old ? old.result : null }));
    }
    S.order = incoming.map(g => g.id);
    S.viewers = { total: 0, games: {} };       // перезапишется ниже
    if (!incoming.length) {
      S.selected = null;
      renderCards();
      applyViewers(payload && payload.viewers);
      showState('empty');
      return;
    }
    showState('live');
    renderCards();
    ensureSelection();
    applyViewers(payload && payload.viewers);
    renderMain();
    if (S.focusSent !== S.selected) sendFocus();   // после (пере)подключения
  }

  function onMove(d) {
    const g = S.games.get(d.gameId);
    if (!g || g.result) return;
    if (d.ply <= g.ply) return;                    // дубликат
    if (d.ply > g.ply + 1) {                       // пропустили ход — запрашиваем актуальный снимок
      if (S.socket) S.socket.emit('tv_join');
      return;
    }
    if (d.san) g.sans.push(d.san);
    g.fen = d.fen || g.fen; g.last = d.last || g.last; g.ply = d.ply; g.turn = d.turn;
    g.whiteTime = d.whiteTime; g.blackTime = d.blackTime; g.running = !!d.running; g.recvAt = performance.now();
    paintCard(g);
    if (g.id === S.selected) renderMain();
  }

  function onEnd(d) {
    const g = S.games.get(d.gameId);
    if (!g) return;
    g.result = { result: d.result, reason: d.reason };
    paintCard(g);
    if (g.id === S.selected) { renderResult(g); paintStrip('top', g, strip('top').el.dataset.c); paintStrip('bot', g, strip('bot').el.dataset.c); }
  }

  function setConn(on) {
    const live = $('tv-live');
    live.classList.toggle('off', !on);
    $('tv-live-label').textContent = on ? 'LIVE' : 'ПЕРЕПОДКЛЮЧЕНИЕ…';
  }

  function join() {
    if (S.joined || !S.socket) return;
    S.joined = true;
    clearTimeout(S.authTimer);
    S.socket.emit('tv_join');
    updateChatInput();
  }

  function connect() {
    if (typeof window.io !== 'function') {
      $('tv-error-text').textContent = 'Не загрузился клиент реального времени. Обновите страницу.';
      showState('error');
      return;
    }
    const sock = window.io();
    S.socket = sock;

    sock.on('connect', () => {
      setConn(true);
      S.joined = false; S.focusSent = null;
      sock.emit('auth');                                    // токен берётся сервером из cookie
      clearTimeout(S.authTimer);
      S.authTimer = setTimeout(join, 1500);                 // гость: ответа auth_ok не будет
    });
    sock.on('auth_ok', (d) => { S.me = d && d.username || null; updateChatInput(); join(); });
    sock.on('auth_error', () => { S.me = null; updateChatInput(); join(); });
    sock.on('disconnect', () => { setConn(false); S.joined = false; S.focusSent = null; updateChatInput(); });
    sock.on('connect_error', () => setConn(false));

    sock.on('tv_top', onTop);
    sock.on('tv_move', onMove);
    sock.on('tv_end', onEnd);
    sock.on('tv_viewers', applyViewers);
    sock.on('tv_chat_history', onChatHistory);
    sock.on('tv_chat_locked', onChatLocked);
    sock.on('tv_chat', (m) => { if (m && m.gameId === S.selected) appendMsg(m); });
    sock.on('error', (msg) => { if (typeof msg === 'string') chatNote(msg); });
    sock.on('chat_banned', () => chatNote('Вы временно отключены от чата.'));
    sock.on('banned', (d) => chatNote('Аккаунт заблокирован' + (d && d.reason ? ': ' + d.reason : '')));

    // Если за 8 секунд ничего не пришло — показываем ошибку (сервер не ответил на tv_join)
    setTimeout(() => {
      if (!S.gotData) {
        $('tv-error-text').textContent = 'Сервер не отвечает. Проверьте соединение — мы продолжим пытаться.';
        showState('error');
      }
    }, 8000);
  }

  // ── старт ─────────────────────────────────────────────────────────────────
  function init() {
    showState('loading');
    $('tv-chat-form').addEventListener('submit', sendChat);
    $('tv-flip').addEventListener('click', () => { S.flipped = !S.flipped; renderMain(); });
    setInterval(tickClocks, 100);
    window.addEventListener('pagehide', () => { try { S.socket && S.socket.emit('tv_leave'); } catch (e) { /* ignore */ } });
    connect();
    // сообщения об успехе — как только пришёл первый tv_top, loading/error заменяются (см. onTop)
  }

  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
  else init();
})();

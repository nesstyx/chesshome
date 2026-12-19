// internal-bridge.js — внутренние эндпоинты Node для Go-сервиса.
//
// Часть REST-доменов переехала в Go (go-service/, см. nginx-go-location.conf).
// Состояние, которое живёт в памяти Node, должно продолжать обновляться,
// поэтому Go дергает эти эндпоинты после каждой записи:
//
//   GET  /internal/presence              — список online-ников (presence-мост)
//   POST /internal/automod/record        — moderation.record(...) от Go-записей
//   POST /internal/sync/blog-post        — upsert статьи в blogPosts (кэш Node)
//   POST /internal/sync/blog-post-deleted
//   POST /internal/sync/news-post        — upsert новости в newsPosts
//   POST /internal/sync/news-post-deleted
//   POST /internal/sync/forum-thread     — upsert темы в forumThreads
//   POST /internal/sync/forum-thread-deleted (+ чистка forumReplies темы)
//   POST /internal/sync/forum-reply      — upsert ответа в forumReplies
//   POST /internal/sync/forum-reply-deleted
//
// Зачем: BotModerator (sweepContent), автомодерация (cross-channel similarity)
// и admин-вкладки продолжают видеть весь контент, как до миграции.
//
// Безопасность: только loopback-сосед + заголовок x-internal-key, сравниваемый
// constant-time (safeSecretEqual). Если INTERNAL_BRIDGE_SECRET не задан —
// эндпоинты отключены (503), Go работает в деградированном режиме (online=false,
// automod-события не доставляются), сайт продолжает работать.
//
// Подключение: require('./internal-bridge') в index.js — ДО routes (порядок
// не критичен: пути /internal/* ни с чем не пересекаются).

'use strict';

const { app } = require('./core');
const moderation = require('./moderation');
const {
  blogPosts, newsPosts, forumThreads, forumReplies,
} = require('./core');

function peerIsLoopback(req) {
  let peer = req.socket && req.socket.remoteAddress;
  if (!peer) return false;
  if (peer.startsWith('::ffff:')) peer = peer.slice(7);
  if (peer === '::1' || peer === '127.0.0.1' || peer.startsWith('127.')) return true;
  return false;
}

const enabled = !!process.env.INTERNAL_BRIDGE_SECRET;

function bridgeGuard(req, res, next) {
  if (!enabled) return res.status(503).json({ error: 'Мост не настроен' });
  if (!peerIsLoopback(req)) return res.status(403).json({ error: 'Запрещено' });
  const key = req.headers['x-internal-key'];
  if (typeof key !== 'string' || !require('./security/secrets').safeSecretEqual(key, process.env.INTERNAL_BRIDGE_SECRET)) {
    return res.status(403).json({ error: 'Запрещено' });
  }
  next();
}

// ── Presence ────────────────────────────────────────────────────────
// Полный список online-ников (исходный регистр) — Go проверяет точным
// сравнением, как onlineUsers.has(username).
app.get('/internal/presence', bridgeGuard, (req, res) => {
  const { onlineUsers } = require('./core');
  res.json({ users: [...onlineUsers] });
});

// ── Automod ─────────────────────────────────────────────────────────
app.post('/internal/automod/record', bridgeGuard, (req, res) => {
  const { username, channel, text, target } = req.body || {};
  if (!username || typeof text !== 'string') return res.status(400).json({ error: 'Нужны username и text' });
  moderation.record({ username, channel, text, target });
  res.json({ ok: true });
});

// ── Синхронизация кэшей Node ────────────────────────────────────────
// upsert в массив: новые записи — unshift (как делали мигрируемые роуты),
// существующие — замена in-place (сохраняется позиция списка).
function upsertInto(list, item, idKey) {
  if (!item || !item[idKey]) return false;
  const idx = list.findIndex(x => x[idKey] === item[idKey]);
  if (idx === -1) { list.unshift(item); } else { list[idx] = item; }
  return true;
}

function removeFrom(list, id, idKey) {
  const idx = list.findIndex(x => x[idKey] === id);
  if (idx !== -1) list.splice(idx, 1);
  return idx !== -1;
}

// Инвалидация кэша пользователя в Node после точечного UPDATE в Go
// (emoji/bio/рейтинги): иначе вечный usersCache продолжал отдавать старые
// поля, а следующий saveUser() из Node затирал правки пользователя в БД.
app.post('/internal/sync/user-invalidate', bridgeGuard, (req, res) => {
  const { username } = req.body || {};
  if (!username || typeof username !== 'string') return res.status(400).json({ error: 'Нужен username' });
  const { usersCache } = require('./core');
  usersCache.delete(username.toLowerCase());
  res.json({ ok: true });
});

app.post('/internal/sync/blog-post', bridgeGuard, (req, res) => {
  const { post } = req.body || {};
  upsertInto(blogPosts, post, 'id');
  res.json({ ok: true });
});

app.post('/internal/sync/blog-post-deleted', bridgeGuard, (req, res) => {
  const { id } = req.body || {};
  removeFrom(blogPosts, id, 'id');
  res.json({ ok: true });
});

app.post('/internal/sync/news-post', bridgeGuard, (req, res) => {
  const { post } = req.body || {};
  upsertInto(newsPosts, post, 'id');
  res.json({ ok: true });
});

app.post('/internal/sync/news-post-deleted', bridgeGuard, (req, res) => {
  const { id } = req.body || {};
  removeFrom(newsPosts, id, 'id');
  res.json({ ok: true });
});

app.post('/internal/sync/forum-thread', bridgeGuard, (req, res) => {
  const { thread } = req.body || {};
  upsertInto(forumThreads, thread, 'id');
  res.json({ ok: true });
});

app.post('/internal/sync/forum-thread-deleted', bridgeGuard, (req, res) => {
  const { id } = req.body || {};
  removeFrom(forumThreads, id, 'id');
  // Ответы удалённой темы из кэша тоже уходят (как handleDeleteForumThread).
  const keep = forumReplies.filter(r => r.threadId !== id);
  forumReplies.splice(0, forumReplies.length, ...keep);
  res.json({ ok: true });
});

app.post('/internal/sync/forum-reply', bridgeGuard, (req, res) => {
  const { reply } = req.body || {};
  upsertInto(forumReplies, reply, 'id');
  res.json({ ok: true });
});

app.post('/internal/sync/forum-reply-deleted', bridgeGuard, (req, res) => {
  const { id } = req.body || {};
  removeFrom(forumReplies, id, 'id');
  res.json({ ok: true });
});

// Health-check моста (без секретов — только факт наличия).
app.get('/internal/health', (req, res) => {
  res.json({ ok: true, bridge: enabled });
});

module.exports = { enabled };

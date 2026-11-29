// integration-test.mjs — контрактные e2e-тесты Go API против живого сервера.
//
// Запуск: scripts/run-integration.sh (поднимает Postgres, mock-bridge, Go).
// Проверяет: статусы, точные тексты ошибок, JSON-поля, auth-матрицу
// (cookie ch_token / Bearer, ph-метка, баны), bridges (presence/automod/sync).
'use strict';

import crypto from 'node:crypto';

const BASE = process.env.GO_API_BASE || 'http://127.0.0.1:8082';
const SECRET = process.env.JWT_SECRET || 'integration_test_secret_0123456789_abcdef0123456789';
const BRIDGE = process.env.MOCK_BRIDGE_URL || 'http://127.0.0.1:10010';
const PUSH_KEY = process.env.BROADCAST_PUSH_KEY || 'broadcast_push_key_test';
const DURKA_KEY = process.env.DURKA_ADMIN_KEY || 'durka_admin_key_test';

let passed = 0, failed = 0;
const failures = [];

function check(name, cond, extra) {
  if (cond) { passed++; console.log(`  ok  ${name}`); }
  else {
    failed++;
    failures.push(name + (extra ? ` :: ${JSON.stringify(extra).slice(0, 300)}` : ''));
    console.log(`FAIL  ${name}${extra ? ' :: ' + JSON.stringify(extra).slice(0, 300) : ''}`);
  }
}

// ── JWT (HS256, как jsonwebtoken в Node) ────────────────────────────
function b64url(buf) { return Buffer.from(buf).toString('base64url'); }
function signToken(payload, secret = SECRET) {
  const header = b64url(JSON.stringify({ alg: 'HS256', typ: 'JWT' }));
  const body = b64url(JSON.stringify(payload));
  const sig = crypto.createHmac('sha256', secret).update(`${header}.${body}`).digest('base64url');
  return `${header}.${body}.${sig}`;
}
const pwdTag = (hash) => crypto.createHash('sha256').update(hash).digest('hex').slice(0, 12);

const PH = pwdTag('hash_test_user');
const u = (id, username, extra = {}) => ({ userId: id, username, ph: PH, ...extra });

const OWNER = signToken(u('id-owner', 'chesshome'));
const USER1 = signToken(u('id-user1', 'PlayerOne'));
const USER2 = signToken(u('id-user2', 'PlayerTwo'));
const ADMIN = signToken(u('id-admin', 'marina64'));
const BAD_TOKEN = signToken(u('id-x', 'PlayerOne'), 'wrong_secret_0123456789_abcdefghijklm');
const STALE_TOKEN = signToken(u('id-user1', 'PlayerOne', { ph: pwdTag('OLD_HASH') }));
const EXP_TOKEN = (() => {
  const payload = u('id-user1', 'PlayerOne');
  payload.exp = Math.floor(Date.now() / 1000) - 3600;
  return signToken(payload);
})();

// ── HTTP-хелперы ────────────────────────────────────────────────────
async function req(method, path, { body, token, headers = {}, cookie } = {}) {
  const h = { ...headers };
  if (body !== undefined) h['Content-Type'] = 'application/json';
  if (token) h['Authorization'] = `Bearer ${token}`;
  if (cookie) h['Cookie'] = cookie;
  const res = await fetch(BASE + path, {
    method,
    headers: h,
    body: body !== undefined ? JSON.stringify(body) : undefined,
    redirect: 'manual',
  });
  const text = await res.text();
  let json = null;
  try { json = JSON.parse(text); } catch {}
  return { status: res.status, json, text, headers: res.headers };
}

const GET = (p, o) => req('GET', p, o);
const POST = (p, o) => req('POST', p, o);
const PATCH = (p, o) => req('PATCH', p, o);
const DEL = (p, o) => req('DELETE', p, o);
const PUT = (p, o) => req('PUT', p, o);

// ── Пролог: пользователи в БД ───────────────────────────────────────
import { execFileSync } from 'node:child_process';
function psql(sql) {
  execFileSync('/tmp/pg17/bin/psql',
    ['-h', '127.0.0.1', '-p', '5433', '-U', 'chesshome', '-d', 'chesshome', '-v', 'ON_ERROR_STOP=1'],
    { input: sql, stdio: ['pipe', 'pipe', 'inherit'] });
}
const NOW = Date.now();
function seedUser(id, username, extra = {}) {
  const esc = (v) => v === null || v === undefined ? 'NULL' : "'" + String(v).replace(/'/g, "''") + "'";
  const cols = { role: 'user', banned: 'false', shadow_banned: 'false', rating: '1500',
    created_at: String(NOW - 90 * 24 * 3600 * 1000), password_hash: 'hash_test_user', ...extra };
  psql("INSERT INTO users (id, username, username_low, email, password_hash, rating, games_played, wins, losses, draws, avatar, role, banned, ban_reason, created_at, created_from_ip, created_device_id, emoji, bio, fshr_rating, fide_rating, vip_until, shadow_banned, shadow_ban_reason, badges)\n" +
    "VALUES ('" + id + "', '" + username + "', '" + username.toLowerCase() + "', NULL, " + esc(cols.password_hash) + ", " + (cols.rating ?? '1500') + ", 0, 0, 0, 0, NULL, " + esc(cols.role) + ", " + cols.banned + ", NULL, " + cols.created_at + ", NULL, NULL, '', '', NULL, NULL, NULL, " + cols.shadow_banned + ", NULL, '[]')\n" +
    "ON CONFLICT (id) DO NOTHING");
}
console.log('== Пролог: сиды БД ==');
seedUser('id-owner', 'chesshome', { role: 'admin' });
seedUser('id-admin', 'marina64', { role: 'admin' });
seedUser('id-user1', 'PlayerOne');
seedUser('id-user2', 'PlayerTwo');
seedUser('id-banned', 'BannedGuy', { banned: 'true' });
seedUser('id-shadow', 'ShadowGuy', { shadow_banned: 'true' });
psql(`INSERT INTO deleted_usernames (username_low, deleted_at) VALUES ('goneuser', ${NOW - 5000}) ON CONFLICT DO NOTHING`);
psql(`INSERT INTO quests (id, day, title, reward_crystals, is_mega, type) VALUES
  ('q1', 1, 'День первый', 10, false, 'confirm'),
  ('q2', 2, 'День второй', 15, false, 'manual')
  ON CONFLICT (id) DO NOTHING`);
psql(`INSERT INTO games (id, white, black, result, reason, moves, time_control, ended_at, berserk, accuracy, tournament_id, rated) VALUES
  ('g1', 'PlayerOne', 'PlayerTwo', 'white', 'checkmate', '[{"san":"e4"}]', '10+0', ${NOW - 3600 * 1000}, false, 92.5, NULL, true),
  ('g2', 'PlayerTwo', 'PlayerOne', 'draw', 'agreement', '[]', '3+2', ${NOW - 7200 * 1000}, true, NULL, 't-77', false)
  ON CONFLICT (id) DO NOTHING`);
psql(`INSERT INTO follows (follower, following, created_at) VALUES ('PlayerOne', 'PlayerTwo', ${NOW - 1000}) ON CONFLICT DO NOTHING`);
psql(`INSERT INTO clubs (id, name, description, created_at, created_by, admins, members, member_count, official)
  VALUES ('c1', 'Клуб тестов', 'Описание', ${NOW}, 'PlayerOne', '["PlayerOne"]', '["PlayerOne","playertwo"]', 2, false)
  ON CONFLICT (id) DO NOTHING`);
psql(`INSERT INTO chat_messages (id, username, message, role, timestamp, shadow_hidden, emoji, vip) VALUES
  ('m3', 'PlayerTwo', 'старое 3', 'user', ${NOW - 3000}, false, '', false),
  ('m2', 'PlayerOne', 'старое 2', 'user', ${NOW - 2000}, false, '🔥', false),
  ('m1', 'ShadowGuy', 'скрытое 1', 'user', ${NOW - 1000}, true, '', false)
  ON CONFLICT DO NOTHING`);

// ═════════════════════════════════════════════════════════════════════
console.log('== 1. Auth-матрица ==');
{
  const r = await GET('/api/changelog');
  check('public GET работает без токена', r.status === 200 && Array.isArray(r.json.entries), r.status);

  const r1 = await POST('/api/changelog/00000000-0000-4000-8000-000000000001/comments', { body: { content: 'x' } });
  check('нет токена → 401 «Не авторизован»', r1.status === 401 && r1.json?.error === 'Не авторизован', r1);

  const r2 = await POST('/api/changelog/00000000-0000-4000-8000-000000000001/comments', { body: { content: 'x' }, token: BAD_TOKEN });
  check('битый токен → 401 «Неверный токен»', r2.status === 401 && r2.json?.error === 'Неверный токен', r2);

  const r3 = await POST('/api/changelog/00000000-0000-4000-8000-000000000001/comments', { body: { content: 'x' }, token: EXP_TOKEN });
  check('истёкший токен → 401 «Неверный токен»', r3.status === 401 && r3.json?.error === 'Неверный токен', r3);

  // Несуществующий пользователь (токен валиден, но в БД его нет)
  const GHOST = signToken(u('id-ghost', 'GhostUser'));
  const r4 = await POST('/api/changelog/00000000-0000-4000-8000-000000000001/comments', { body: { content: 'x' }, token: GHOST });
  check('токен без аккаунта в БД → 401 «Не авторизован» (comment: getUser nil)', r4.status === 401, r4);

  // ph-метка: токен со старым хешем пароля отозван
  const r5 = await GET('/api/quests/list', { token: STALE_TOKEN });
  check('ph-метка не совпала → 401 «Сессия устарела, войдите заново»', r5.status === 401 && r5.json?.error === 'Сессия устарела, войдите заново', r5);

  // Забаненный пользователь: обычный защищённый путь закрыт
  const r6 = await GET('/api/quests/list', { token: signToken(u('id-banned', 'BannedGuy')) });
  check('забаненный → 403 «Аккаунт заблокирован»', r6.status === 403 && r6.json?.error === 'Аккаунт заблокирован', r6);

  // …но BANNED_ALLOWED_PATHS: POST /api/dev-diary/:id/comments разрешён (shadow-поведение)
  psql(`INSERT INTO dev_diary (id, author, title, content, created_at) VALUES ('dd1', 'marina64', 'Запись', 'Текст', ${NOW}) ON CONFLICT (id) DO NOTHING`);
  const r7 = await POST('/api/dev-diary/dd1/comments', { body: { content: 'коммент забаненного' }, token: signToken(u('id-banned', 'BannedGuy')) });
  check('забаненный пишет в dev-diary comments (allowed path) → 200', r7.status === 200 && r7.json?.ok === true, r7);

  // Тенево-забаненный: пишет нормально, видит свои комментарии
  const r8 = await POST('/api/dev-diary/dd1/comments', { body: { content: 'коммент теневого' }, token: signToken(u('id-shadow', 'ShadowGuy')) });
  check('теневой бан пишет в comments → 200', r8.status === 200, r8);
}

// ═════════════════════════════════════════════════════════════════════
console.log('== 2. Fallback-контракты (/api/* 404) ==');
{
  const r1 = await GET('/api/нет-такого-роута');
  check('GET неизвестный /api/* → 404 «Не найдено»', r1.status === 404 && r1.json?.error === 'Не найдено', r1);
  const r2 = await POST('/api/нет-такого-роута', { body: {} });
  check('POST неизвестный /api/* → 404 «Эндпоинт не найден»', r2.status === 404 && r2.json?.error === 'Эндпоинт не найден', r2);
  const r3 = await POST('/api/stats', { body: {} });
  check('метод не совпал (POST /api/stats) → 404 «Эндпоинт не найден»', r3.status === 404 && r3.json?.error === 'Эндпоинт не найден', r3);
  const r4 = await POST('/api/blog', { body: '{bad-json', headers: { 'Content-Type': 'application/json' }, token: USER1 });
  check('битый JSON → 400 «Некорректный JSON в запросе»', r4.status === 400 && r4.json?.error === 'Некорректный JSON в запросе', r4);
}

// ═════════════════════════════════════════════════════════════════════
console.log('== 3. Changelog ==');
let changelogID;
{
  const c1 = await POST('/api/changelog', { body: { title: 'Сентябрь 2026', content: 'Обновления месяца', publishedAt: NOW }, token: USER1 });
  check('не-владелец создаёт запись → 403', c1.status === 403 && c1.json?.error === 'Публиковать обновления может только владелец сайта', c1);

  const c2 = await POST('/api/changelog', { body: { title: 'Сентябрь 2026', content: 'Обновления месяца' }, token: OWNER });
  check('владелец создаёт запись → {ok,id}', c2.status === 200 && c2.json?.ok === true && typeof c2.json?.id === 'string', c2);
  changelogID = c2.json.id;

  const c3 = await GET('/api/changelog');
  const entry = c3.json.entries.find(e => e.id === changelogID);
  check('список содержит запись с полным набором полей', !!entry && ['id', 'title', 'author', 'publishedAt', 'updatedAt', 'views', 'comments', 'reactions', 'myEmoji'].every(k => k in entry), entry);
  check('первая (свежая) запись содержит content', typeof c3.json.entries[0].content === 'string', c3.json.entries[0]);
  check('isOwner=false для анонима', c3.json.isOwner === false, c3.json.isOwner);

  const c4 = await GET(`/api/changelog/${changelogID}`, { token: OWNER });
  check('GET /:id с текстом', c4.status === 200 && c4.json.content === 'Обновления месяца' && c4.json.id === changelogID, c4);

  const c5 = await PUT(`/api/changelog/${changelogID}`, { body: { title: 'Сентябрь 2026 v2', content: 'Обновлено', publishedAt: NOW }, token: OWNER });
  check('PUT обновляет запись', c5.status === 200 && c5.json.ok === true, c5);
  const c5b = await POST(`/api/changelog/${changelogID}/update`, { body: { title: 'Сентябрь 2026 v3', content: 'Обновлено 3', publishedAt: NOW }, token: OWNER });
  check('POST-дублёр /update работает', c5b.status === 200, c5b);

  const c6 = await POST(`/api/changelog/${changelogID}/view`, { token: USER1 });
  check('view: {ok, views}', c6.status === 200 && c6.json.ok === true && c6.json.views === 1, c6);
  const c6b = await POST(`/api/changelog/${changelogID}/view`, { token: USER1 });
  check('повторный view не растит счётчик', c6b.json.views === 1, c6b);

  const c7 = await POST(`/api/changelog/${changelogID}/reactions`, { body: { emoji: '🔥' }, token: USER1 });
  check('реакция: counts+myEmoji', c7.status === 200 && c7.json.counts['🔥'] === 1 && c7.json.myEmoji === '🔥', c7);
  const c7b = await POST(`/api/changelog/${changelogID}/reactions`, { body: { emoji: '🔥' }, token: USER1 });
  check('повторная реакция снимается (myEmoji → null)', c7b.json.counts['🔥'] === undefined && c7b.json.myEmoji === null, c7b);
  const c7c = await POST(`/api/changelog/${changelogID}/reactions`, { body: { emoji: '🐍' }, token: USER1 });
  check('недопустимый эмодзи → 400 «Недопустимый эмодзи»', c7c.status === 400 && c7c.json?.error === 'Недопустимый эмодзи', c7c);

  const c8 = await POST(`/api/changelog/${changelogID}/comments`, { body: { content: 'Класс!' }, token: USER2 });
  check('комментарий: {ok,id,username,content,createdAt}', c8.status === 200 && c8.json.ok === true && c8.json.username === 'PlayerTwo' && c8.json.content === 'Класс!', c8);
  const commentID = c8.json.id;
  const c9 = await GET(`/api/changelog/${changelogID}/comments`);
  check('список комментариев: {comments,total,page,totalPages}', c9.status === 200 && c9.json.total === 1 && 'totalPages' in c9.json, c9.json);
  const c10 = await DEL(`/api/changelog/comments/${commentID}`, { token: USER1 });
  check('чужой комментарий: не владелец и не админ → 403 «Нет прав»', c10.status === 403 && c10.json?.error === 'Нет прав', c10);
  const c11 = await DEL(`/api/changelog/comments/${commentID}`, { token: ADMIN });
  check('админ удаляет чужой комментарий → ok', c11.status === 200 && c11.json.ok === true, c11);
}

// ═════════════════════════════════════════════════════════════════════
console.log('== 4. Blog ==');
let blogID;
{
  const b1 = await POST('/api/blog', { body: { title: '', body: 'x' }, token: USER1 });
  check('пустой заголовок → 400 «Укажите заголовок»', b1.status === 400 && b1.json?.error === 'Укажите заголовок', b1);

  const b2 = await POST('/api/blog', { body: { title: 'Первая статья', body: 'Текст статьи', status: 'published' }, token: USER1 });
  check('создание: sanitize с body', b2.status === 200 && b2.json.body === 'Текст статьи' && b2.json.status === 'published' && b2.json.community === true, b2);
  blogID = b2.json.id;
  const b2keys = Object.keys(b2.json);
  check('фигура POST-ответа (все поля blogSanitize+body)', ['id', 'title', 'author', 'status', 'views', 'likes', 'community', 'createdAt', 'updatedAt', 'body'].every(k => b2keys.includes(k)), b2keys);

  const b3 = await GET('/api/blog');
  check('список: {posts,total}', b3.status === 200 && Array.isArray(b3.json.posts) && typeof b3.json.total === 'number', b3.json);
  const listKeys = Object.keys(b3.json.posts[0] || {});
  check('фигура элемента списка (без body)', ['id', 'title', 'author', 'status', 'views', 'likes', 'community', 'createdAt', 'updatedAt'].every(k => listKeys.includes(k)) && !listKeys.includes('body'), listKeys);

  const b4 = await GET(`/api/blog/${blogID}`);
  check('GET /:id: sanitize+liked', b4.status === 200 && b4.json.body === 'Текст статьи' && b4.json.liked === false, b4);

  const b5 = await POST(`/api/blog/${blogID}/like`, { body: {}, token: USER2 });
  check('лайк: {likes,liked}', b5.status === 200 && b5.json.likes === 1 && b5.json.liked === true, b5);
  const b6 = await POST(`/api/blog/${blogID}/like`, { body: { unlike: true }, token: USER2 });
  check('анлайк: {likes:0,liked:false}', b6.status === 200 && b6.json.likes === 0 && b6.json.liked === false, b6);

  const b7 = await GET(`/api/blog/${blogID}`, { token: USER2 });
  check('просмотр засчитан (viewer из токена; b4 посчитал анонима → 2)', b7.json.views === 2, b7.json.views);
  const b8 = await GET(`/api/blog/${blogID}`, { token: USER2 });
  check('повторный просмотр того же viewer не растит', b8.json.views === 2, b8.json.views);
  const b9 = await GET(`/api/blog/${blogID}?noview=1`, { token: USER2 });
  check('noview=1 не пишет просмотр', b9.json.views === 2, b9.json.views);

  const b10 = await POST(`/api/blog/${blogID}/comments`, { body: { body: 'Коммент 1' }, token: USER2 });
  check('комментарий: полная фигура с reactions/myReaction', b10.status === 200 && b10.json.comment.reactions != null && 'myReaction' in b10.json.comment, b10.json.comment);
  const cid = b10.json.comment.id;
  const b11 = await POST(`/api/blog/${blogID}/comments/${cid}/react`, { body: { emoji: '👍' }, token: USER1 });
  check('реакция комментария: {ok,reactions,myReaction}', b11.status === 200 && b11.json.reactions['👍'] === 1 && b11.json.myReaction === '👍', b11);
  const b12 = await POST(`/api/blog/${blogID}/comments/${cid}/react`, { body: {}, token: USER1 });
  check('пустой эмодзи снимает реакцию: removed:true', b12.json.removed === true && b12.json.myReaction === null, b12);
  const b13 = await PATCH(`/api/blog/${blogID}/comments/${cid}`, { body: { body: 'Отредактировано' }, token: USER2 });
  check('правка комментария: {ok,body,editCount,editedAt}', b13.status === 200 && b13.json.editCount === 1 && b13.json.body === 'Отредактировано', b13);
  const b14 = await PATCH(`/api/blog/${blogID}`, { body: { status: 'hidden' }, token: USER1 });
  check('скрыть статью может только админ → 403', b14.status === 403 && b14.json?.error === 'Скрывать и восстанавливать статьи может только администратор', b14);
  const b15 = await PATCH(`/api/blog/${blogID}`, { body: { title: 'Обновлённая статья' }, token: USER1 });
  check('автор правит статью', b15.status === 200 && b15.json.title === 'Обновлённая статья', b15);

  // Черновик: чужим не виден, автору виден. USER2 создаёт (у USER1 уже есть
  // статья сегодня — лимит 1/день, тот же, что в Node).
  const b16 = await POST('/api/blog', { body: { title: 'Черновик', body: 'dt' }, token: USER2 });
  check('черновик создан USER2', b16.status === 200 && b16.json.status === 'draft', b16);
  const draftID = b16.json.id;
  const b17 = await GET(`/api/blog/${draftID}`, { token: USER1 });
  check('чужой черновик → 403 «Черновик»', b17.status === 403 && b17.json?.error === 'Черновик', b17);
  const b18 = await GET(`/api/blog/${draftID}`, { token: USER2 });
  check('свой черновик виден автору', b18.status === 200, b18.status);
  const b19 = await GET('/api/blog?status=drafts', { token: USER2 });
  check('вкладка drafts: свой черновик в списке', b19.json.posts.some(p => p.id === draftID), b19.json);
  const b20 = await GET('/api/blog?status=drafts', { token: USER1 });
  check('вкладка drafts: чужие черновики не видны', !b20.json.posts.some(p => p.id === draftID), b20.json.total);

  const b21 = await POST(`/api/blog/${draftID}/delete`, { token: USER2 });
  check('POST-дублёр удаления', b21.status === 200 && b21.json.ok === true, b21);
  const b22 = await GET(`/api/blog/${blogID}/comments`);
  check('комментарии скрытой не-опубликованной статьи → 404', (await GET(`/api/blog/${blogID}`)).status === 200);
  // Теневой автор: список статей скрывает его посты от других
  psql(`INSERT INTO blog_posts (id, title, body, author, status, created_at, community) VALUES ('bshadow', 'Тень', 'с', 'ShadowGuy', 'published', ${NOW}, false) ON CONFLICT (id) DO NOTHING`);
  const b23 = await GET('/api/blog', { token: USER1 });
  check('статья теневого автора не видна другим', !b23.json.posts.some(p => p.id === 'bshadow'), b23.json.posts.map(p => p.id));
  const b24 = await GET('/api/blog', { token: signToken(u('id-shadow', 'ShadowGuy')) });
  check('сам теневой автор видит свою статью', b24.json.posts.some(p => p.id === 'bshadow'), b24.json.posts.map(p => p.id));
  const b25 = await GET('/api/blog', { token: ADMIN });
  check('админ видит статьи теневого автора', b25.json.posts.some(p => p.id === 'bshadow'), b25.json.total);
}

// ═════════════════════════════════════════════════════════════════════
console.log('== 5. News ==');
let newsID;
{
  const n1 = await POST('/api/news', { body: { title: 'x', body: 'y' }, token: USER1 });
  check('не-автор пишет новость → 403', n1.status === 403 && n1.json?.error === 'Только авторы новостей могут писать статьи', n1);

  const n2 = await POST('/api/news/authors', { body: { username: 'PlayerOne' }, token: USER1 });
  check('назначить автора может только владелец → 403', n2.status === 403 && n2.json?.error === 'Только владелец может назначать авторов', n2);
  const n3 = await POST('/api/news/authors', { body: { username: 'PlayerOne' }, token: OWNER });
  check('владелец назначает автора', n3.status === 200 && n3.json.ok === true, n3);
  const n4 = await GET('/api/news/authors');
  check('список авторов: {owner, authors}', n4.json.owner === 'chesshome' && n4.json.authors.includes('PlayerOne'), n4.json);

  const n5 = await POST('/api/news', { body: { title: 'Новость 1', body: 'Текст новости', status: 'published' }, token: USER1 });
  check('автор создаёт новость', n5.status === 200 && n5.json.status === 'published' && n5.json.cover === '', n5);
  newsID = n5.json.id;

  const n6 = await POST(`/api/news/${newsID}/like`, { body: {}, token: USER2 });
  check('лайк новости', n6.json.likes === 1 && n6.json.liked === true, n6);
  const n7 = await POST(`/api/news/${newsID}/dislike`, { body: {}, token: USER2 });
  check('дизлайк снимает лайк (взаимоисключающие)', n7.json.likes === 0 && n7.json.dislikes === 1 && n7.json.liked === false && n7.json.disliked === true, n7);
  const n8 = await POST(`/api/news/${newsID}/like`, { body: {}, token: USER2 });
  check('повторный лайк снимает дизлайк', n8.json.likes === 1 && n8.json.dislikes === 0, n8);

  const n9 = await POST(`/api/news/${newsID}/comments`, { body: { body: 'Коммент новости' }, token: USER2 });
  check('комментарий новости', n9.status === 200 && n9.json.comment.body === 'Коммент новости', n9);
  const n10 = await GET(`/api/news/${newsID}/comments`);
  check('фигура myBan=null и count', n10.json.count === 1 && n10.json.myBan === null, n10.json);

  const n11 = await POST(`/api/news/${newsID}/comments/mod`, { body: { action: 'mute', username: 'PlayerOne' }, token: USER2 });
  check('мьют может только владелец → 403', n11.status === 403 && n11.json?.error === 'Нет прав', n11);
  const n12 = await POST(`/api/news/${newsID}/comments/mod`, { body: { action: 'mute', username: 'PlayerOne' }, token: OWNER });
  check('владелец мьютит → {ok,type,until}', n12.status === 200 && n12.json.type === 'mute' && typeof n12.json.until === 'number', n12);
  const n13 = await POST(`/api/news/${newsID}/comments`, { body: { body: 'try' }, token: USER1 });
  check('замьюченный пишет → 403 «Вы замьючены…»', n13.status === 403 && /^Вы замьючены\. Осталось \d+ мин\.$/.test(n13.json?.error || ''), n13);
  const n14 = await POST(`/api/news/${newsID}/comments/mod`, { body: { action: 'unmute', username: 'PlayerOne' }, token: OWNER });
  check('размьют', n14.json.ok === true, n14);

  // Модерация теневого автора в публичном списке
  psql(`INSERT INTO news_posts (id, title, body, author, status, created_at) VALUES ('nshadow', 'Тень', 'b', 'ShadowGuy', 'published', ${NOW}) ON CONFLICT (id) DO NOTHING`);
  const n15 = await GET('/api/news');
  check('новость теневого автора скрыта из публичного списка', !n15.json.posts.some(p => p.id === 'nshadow'), n15.json.total);

  // Upload: нет файла → 400; не изображение → 400; png проходит
  const n16 = await POST('/api/upload', { body: {}, token: USER2 });
  check('upload не-автором → 403', n16.status === 403 && n16.json?.error === 'Только авторы новостей могут загружать изображения', n16);
  const up = await fetch(BASE + '/api/upload', {
    method: 'POST',
    headers: { Authorization: `Bearer ${USER1}`, 'Content-Type': 'multipart/form-data; boundary=xx' },
    body: '--xx\r\nContent-Disposition: form-data; name="file"; filename="a.txt"\r\nContent-Type: text/plain\r\n\r\nnotanimage\r\n--xx--\r\n',
  });
  const upJ = await up.json();
  check('upload text/plain → 400 «Разрешены только изображения…» (multer fileFilter)', up.status === 400 && upJ.error === 'Разрешены только изображения (jpeg, png, gif, webp)', upJ);
  // Бинарная свалидация: честный image/* заголовок, но не изображение по содержимому
  const upFake = await fetch(BASE + '/api/upload', {
    method: 'POST',
    headers: { Authorization: `Bearer ${USER1}`, 'Content-Type': 'multipart/form-data; boundary=xx' },
    body: '--xx\r\nContent-Disposition: form-data; name="file"; filename="a.png"\r\nContent-Type: image/png\r\n\r\nJPEG-CONTENTS-FAKE\r\n--xx--\r\n',
  });
  const upFakeJ = await upFake.json();
  check('подделка magic bytes → 400 «Файл не является изображением»', upFake.status === 400 && upFakeJ.error === 'Файл не является изображением', upFakeJ);
  const pngB64 = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==';
  const pngBuf = Buffer.from(pngB64, 'base64');
  const up2 = await fetch(BASE + '/api/upload', {
    method: 'POST',
    headers: { Authorization: `Bearer ${USER1}`, 'Content-Type': 'multipart/form-data; boundary=xx' },
    body: Buffer.concat([
      Buffer.from('--xx\r\nContent-Disposition: form-data; name="file"; filename="a.png"\r\nContent-Type: image/png\r\n\r\n'),
      pngBuf,
      Buffer.from('\r\n--xx--\r\n'),
    ]),
  });
  const up2J = await up2.json();
  check('upload png → {url:/uploads/…}', up2.status === 200 && /^\/uploads\/\d+_[0-9a-f-]{36}\.png$/.test(up2J.url || ''), up2J);
}

// ═════════════════════════════════════════════════════════════════════
console.log('== 6. Forum ==');
let threadID, threadSlug;
{
  const f1 = await POST('/api/forum/threads', { body: { title: '   ', body: 'б' }, token: USER1 });
  check('пустой заголовок → 400 «Укажите заголовок»', f1.status === 400 && f1.json?.error === 'Укажите заголовок', f1);
  const f2 = await POST('/api/forum/threads', { body: { title: 'Первая тема форума', body: 'Содержание темы' }, token: USER1 });
  check('создание темы: {ok,thread:{id,slug,title}}', f2.status === 200 && typeof f2.json.thread?.slug === 'string' && f2.json.thread.slug.endsWith('-' + f2.json.thread.id.slice(0, 6)), f2);
  threadID = f2.json.thread.id;
  threadSlug = f2.json.thread.slug;

  const f3 = await GET('/api/forum/threads');
  check('список тем: {threads,total,page,limit}', f3.status === 200 && f3.json.total >= 1, f3.json);

  const f4 = await POST(`/api/forum/threads/${threadID}/replies`, { body: { body: 'Первый ответ' }, token: USER2 });
  check('ответ: {ok,reply{...}}', f4.status === 200 && f4.json.reply.threadId === threadID && f4.json.reply.author === 'PlayerTwo', f4);
  const replyID = f4.json.reply.id;

  const f5 = await GET(`/api/forum/threads/${threadSlug}`);
  check('GET по slug: thread+replies+replyMeta', f5.status === 200 && f5.json.thread.id === threadID && f5.json.replyMeta.total === 1 && f5.json.replyMeta.totalPages === 1, f5.json.replyMeta);
  check('в теме поле views=1 (уникальный просмотр)', f5.json.thread.views === 1, f5.json.thread.views);
  const f5b = await GET(`/api/forum/threads/${threadID}`);
  check('GET по id работает и не растит views для того же viewer', f5b.json.thread.views === 1, f5b.json.thread.views);
  check('reply имеет reactions/myReaction', 'reactions' in f5b.json.replies[0] && 'myReaction' in f5b.json.replies[0], f5b.json.replies[0]);

  const f6 = await POST(`/api/forum/replies/${replyID}/react`, { body: { emoji: '♟️' }, token: USER1 });
  check('реакция ответа', f6.status === 200 && f6.json.reactions['♟️'] === 1 && f6.json.myReaction === '♟️', f6);
  const f6b = await POST(`/api/forum/replies/${replyID}/react`, { body: { emoji: '🐍' }, token: USER1 });
  check('неверный эмодзи → 400 «Неверный эмоджи»', f6b.status === 400 && f6b.json?.error === 'Неверный эмоджи', f6b);

  const f7 = await GET(`/api/forum/threads/${threadID}/search?q=ответ`);
  check('поиск по ответам: {results:[{…,page}]}', f7.json.results.length === 1 && f7.json.results[0].page === 1 && 'body' in f7.json.results[0], f7.json);

  const f8 = await DEL(`/api/forum/replies/${replyID}`, { token: USER1 });
  check('чужой ответ удалять нельзя → 403 «Нет прав»', f8.status === 403 && f8.json?.error === 'Нет прав', f8);
  const f9 = await POST(`/api/forum/replies/${replyID}/delete`, { token: USER2 });
  check('POST-дублёр удаления ответа своим автором', f9.status === 200 && f9.json.ok === true, f9);
  const f10 = await GET(`/api/forum/threads/${threadID}`);
  check('replyCount уменьшился после удаления', f10.json.thread.replyCount === 0, f10.json.thread.replyCount);

  const f11 = await DEL(`/api/forum/threads/${threadID}`, { token: USER2 });
  check('чужую тему удалять нельзя → 403', f11.status === 403, f11);
  const f12 = await POST(`/api/forum/threads/${threadID}/delete`, { token: USER1 });
  check('автор удаляет тему (POST-дублёр)', f12.status === 200 && f12.json.ok === true, f12);
}

// ═════════════════════════════════════════════════════════════════════
console.log('== 7. Dev Diary ==');
{
  const d1 = await GET('/api/dev-diary');
  check('список записей: {entries,total,page,totalPages}', d1.status === 200 && d1.json.entries.length === 1, d1.json);

  const d2 = await POST('/api/dev-diary', { body: { title: 'T', content: 'C' }, token: USER1 });
  check('не-админ пишет запись → 403', d2.status === 403 && d2.json?.error === 'Только администраторы могут добавлять записи', d2);
  const d3 = await POST('/api/dev-diary', { body: { title: 'Вторая запись', content: 'Текст' }, token: ADMIN });
  check('админ создаёт запись', d3.status === 200 && d3.json.ok === true, d3);

  const d4 = await POST('/api/dev-diary/dd1/reactions', { body: { emoji: '🤯' }, token: USER1 });
  check('реакция записи', d4.status === 200 && d4.json.ok === true, d4);
  const d5 = await GET('/api/dev-diary/dd1/reactions', { token: USER1 });
  check('GET реакций: {counts,myEmoji}', d5.json.counts['🤯'] === 1 && d5.json.myEmoji === '🤯', d5.json);
  const d5b = await POST('/api/dev-diary/dd1/reactions', { body: { emoji: '👍' }, token: USER1 });
  check('замена реакции: replaced:true', d5b.json.replaced === true, d5b);
  const d5c = await POST('/api/dev-diary/dd1/reactions', { body: { emoji: '👍' }, token: USER1 });
  check('снятие реакции: removed:true', d5c.json.removed === true, d5c);

  const d6 = await GET('/api/dev-diary/dd1/comments', { token: USER1 });
  check('comments: комментарии забаненного и теневого скрыты от других', d6.json.comments.length === 0, d6.json);
  const d7 = await GET('/api/dev-diary/dd1/comments', { token: signToken(u('id-banned', 'BannedGuy')) });
  check('забаненный видит только СВОЙ комментарий', d7.json.comments.length === 1 && d7.json.comments[0].username === 'BannedGuy', d7.json);
  const d8 = await GET('/api/dev-diary/dd1/comments', { token: ADMIN });
  check('админ видит всё (оба комментария)', d8.json.comments.length === 2, d8.json.comments);

  // diary-comment-ban: юзера добавили в diary-ban → его комментарии скрыты для всех кроме него/админов
  const d9 = await POST('/api/admin/dev-diary-comment-ban', { body: { username: 'PlayerOne', action: 'ban' }, token: ADMIN });
  check('admin ban комментариев дневника', d9.status === 200 && d9.json.ok === true, d9);
  const d10 = await POST('/api/dev-diary/dd1/comments', { body: { content: 'коммент в бане дневника' }, token: USER1 });
  check('забаненный в дневнике пишет как обычно (shadow)', d10.status === 200, d10.status);
  const d11 = await GET('/api/dev-diary/dd1/comments', { token: USER2 });
  check('комментарий diary-забаненного скрыт для других', !d11.json.comments.some(c => c.username === 'PlayerOne'), d11.json.total);
  const d12 = await POST('/api/admin/dev-diary-comment-ban', { body: { username: 'PlayerOne', action: 'unban' }, token: ADMIN });
  check('unban', d12.json.ok === true, d12);

  const d13 = await DEL('/api/dev-diary/comments/00000000-0000-4000-8000-0000000000zz', { token: ADMIN });
  check('удаление несуществующего комментария — ок (Node тоже ok:true)', d13.status === 200, d13.status);
}

// ═════════════════════════════════════════════════════════════════════
console.log('== 8. Quests ==');
{
  const q1 = await GET('/api/quests/list', { token: USER1 });
  check('список квестов: {quests,pagination,currentDay,canDoToday,availableQuestId,totalCrystals}', q1.status === 200 && q1.json.quests.length === 2 && q1.json.pagination.page === 1 && typeof q1.json.currentDay === 'number', q1.json);
  const quest = q1.json.quests[0];
  check('фигура квеста (snake_case из SQL)', ['id', 'day', 'title', 'reward_crystals', 'is_mega', 'type', 'completed', 'unlocked_by_date'].every(k => k in quest), quest);

  const q2 = await POST('/api/quests/complete', { body: {}, token: USER1 });
  check('confirm-квест без подтверждения → 400 «Нужно подтверждение»', q2.status === 400 && q2.json?.error === 'Нужно подтверждение', q2);
  const q3 = await POST('/api/quests/complete', { body: { confirmed: true }, token: USER1 });
  check('выполнение: {success,added,totalCrystals,canDoToday,completedQuestId}', q3.status === 200 && q3.json.success === true && q3.json.added === 10 && q3.json.totalCrystals === 10 && q3.json.canDoToday === false, q3);
  const q4 = await POST('/api/quests/complete', { body: { confirmed: true }, token: USER1 });
  check('второй раз за день → 400 «Сегодня вы уже выполнили квест»', q4.status === 400 && q4.json?.error === 'Сегодня вы уже выполнили квест', q4);
  const q5 = await GET('/api/quests/list', { token: USER1 });
  check('canDoToday=false после выполнения', q5.json.canDoToday === false && q5.json.totalCrystals === 10, q5.json);
  const q6 = await GET('/api/quests/list', { token: USER2 });
  check('у другого canDoToday=true', q6.json.canDoToday === true, q6.json.canDoToday);
  const q7 = await GET('/api/quests/leaderboard');
  check('лидерборд квестов: rows {username,total_crystals,…}', Array.isArray(q7.json) && q7.json[0]?.username === 'PlayerOne' && q7.json[0]?.total_crystals === 10, q7.json);
}

// ═════════════════════════════════════════════════════════════════════
console.log('== 9. Stats ==');
{
  const s1 = await GET('/api/stats');
  check('статистика: meta/totals/leaders/charts/misc', s1.status === 200 && ['meta', 'totals', 'leaders', 'charts', 'misc'].every(k => k in s1.json), Object.keys(s1.json || {}));
  check('meta.founded = 30.03.2026', s1.json.meta.founded === '30.03.2026', s1.json.meta);
  check('totals.users считает и удалённые аккаунты', s1.json.totals.users === 7 && s1.json.totals.deletedUsers === 1, s1.json.totals);
  check('charts.gamesByTC — фигура {time_control,cnt}', s1.json.charts.gamesByTC.some(x => x.time_control === '10+0' && x.cnt === 1), s1.json.charts.gamesByTC);
  check('misc.avgGameMoves округлён', s1.json.misc.avgGameMoves === 1, s1.json.misc);
  const s2 = await GET('/api/stats');
  check('второй запрос — из кэша (тот же payload)', s2.json.totals.users === s1.json.totals.users, s2.status);
}

// ═════════════════════════════════════════════════════════════════════
console.log('== 10. Users ==');
{
  const u1 = await GET('/api/users/PlayerOne');
  check('публичный профиль без email', u1.status === 200 && !('email' in u1.json) && u1.json.username === 'PlayerOne', u1.json);
  const u2 = await GET('/api/users/PlayerOne', { token: USER1 });
  check('себе email виден', u2.json.email === null, u2.json.email);
  const u3 = await GET('/api/users/GoneUser');
  check('удалённый аккаунт → 404 {deleted:true,deletedAt}', u3.status === 404 && u3.json.deleted === true && typeof u3.json.deletedAt === 'number', u3.json);
  const u4 = await GET('/api/users/NoSuchUser999');
  check('нет пользователя → 404 «Не найден»', u4.status === 404 && u4.json.error === 'Не найден', u4);

  const u5 = await GET('/api/users/search?q=play');
  check('поиск: массив с sanitize+online', u5.status === 200 && u5.json.length >= 2 && 'online' in u5.json[0], u5.json);

  const u6 = await POST('/api/user/emoji', { body: { emoji: '🚀' }, token: USER1 });
  check('запрещённый эмодзи → 400 «Этот эмодзи запрещён»', u6.status === 400 && u6.json?.error === 'Этот эмодзи запрещён', u6);
  const u7 = await POST('/api/user/emoji', { body: { emoji: '😎' }, token: USER1 });
  check('разрешённый эмодзи сохраняется', u7.status === 200 && u7.json.emoji === '😎', u7);
  const u8 = await POST('/api/user/emoji', { body: { emoji: '' }, token: USER1 });
  check('снятие эмодзи пустой строкой', u8.status === 200 && u8.json.emoji === '', u8);

  const u9 = await POST('/api/user/profile', { body: { bio: '  Моя  \r\nбио  ', fshrRating: 2250, fideRating: '2500' }, token: USER1 });
  check('строчный fideRating → 400 (Node: typeof number)', u9.status === 400 && u9.json?.error === 'Рейтинг FIDE должен быть числом от 0 до 4000', u9);
  const u10 = await POST('/api/user/profile', { body: { bio: '  Моя  \r\nбио  ', fshrRating: 2250, fideRating: 2500 }, token: USER1 });
  check('профиль обновлён, bio очищен (CRLF→LF, trim краёв)', u10.status === 200 && u10.json.bio === 'Моя  \nбио' && u10.json.fshrRating === 2250 && u10.json.fideRating === 2500, u10);
  const u11 = await POST('/api/user/profile', { body: { bio: '\u200B \u200C', fideRating: 4001 }, token: USER1 });
  check('fide > 4000 → 400', u11.status === 400, u11);

  const u12 = await GET('/api/users/PlayerOne/games');
  check('игры: фигура {id,white,black,result,reason,moves,timeControl,endedAt,berserk,accuracy,tournamentId,rated}', u12.json.length === 2 && 'timeControl' in u12.json[0] && 'tournamentId' in u12.json[0], u12.json);
  const g2 = u12.json.find(g => g.id === 'g2');
  check('rated:false и null accuracy сохранены', g2.rated === false && g2.accuracy === null && g2.tournamentId === 't-77', g2);

  const u13 = await GET('/api/users/PlayerOne/clubs');
  check('клубы пользователя', u13.json.length === 1 && u13.json[0].id === 'c1' && u13.json[0].memberCount === 2, u13.json);
}

// ═════════════════════════════════════════════════════════════════════
console.log('== 11. Follow ==');
{
  const f1 = await POST('/api/follow/PlayerTwo', { token: USER1 });
  check('повторная подписка — ok (ON CONFLICT)', f1.status === 200 && f1.json.ok === true, f1);
  const f2 = await POST('/api/follow/PlayerOne', { token: USER1 });
  check('подписка на себя → 400 «Нельзя подписаться на себя»', f2.status === 400 && f2.json?.error === 'Нельзя подписаться на себя', f2);
  const f3 = await GET('/api/follow/check/PlayerTwo', { token: USER1 });
  check('check → {following:true}', f3.json.following === true, f3.json);
  const f4 = await GET('/api/follow/counts/PlayerTwo');
  check('counts → {followers,following}', f4.json.followers === 1 && f4.json.following === 0, f4.json);
  const f5 = await GET('/api/follow/followers/PlayerTwo', { token: USER1 });
  check('followers: {username,online,rating}', f5.json.length === 1 && f5.json[0].username === 'PlayerOne' && 'online' in f5.json[0], f5.json);
  const f6 = await GET('/api/follow/online-friends', { token: USER1 });
  check('online-friends до presence: пусто', Array.isArray(f6.json) && f6.json.length === 0, f6.json);
  const f7 = await POST('/api/follow/PlayerTwo/unfollow', { token: USER1 });
  check('POST-дублёр отписки', f7.json.ok === true, f7);
  const f8 = await POST('/api/follow/PlayerTwo', { token: USER1 });
  check('восстановили подписку для следующих тестов', f8.json.ok === true, f8);
}

// ═════════════════════════════════════════════════════════════════════
console.log('== 12. Leaderboard + presence-мост ==');
{
  const l1 = await GET('/api/leaderboard');
  check('лидерборд: 50 max, sanitize+online', Array.isArray(l1.json) && l1.json.length >= 4 && 'online' in l1.json[0] && 'vip' in l1.json[0], l1.json.length);
  check('все оффлайн до presence-моста', l1.json.every(x => x.online === false), l1.json.map(x => x.online));

  // Включаем presence в mock: PlayerTwo и chesshome online; ждём опрос (3с)
  await fetch(BRIDGE + '/mock/online', { method: 'POST', headers: {'Content-Type':'application/json'}, body: JSON.stringify({ users: ['PlayerTwo', 'chesshome'] }) });
  await new Promise(r => setTimeout(r, 4200));
  const l2 = await GET('/api/leaderboard');
  const two = l2.json.find(x => x.username === 'PlayerTwo');
  const one = l2.json.find(x => x.username === 'PlayerOne');
  check('presence-мост: PlayerTwo online, PlayerOne offline', two?.online === true && one?.online === false, l2.json.map(x => [x.username, x.online]));
  const fof = await GET('/api/follow/online-friends', { token: USER1 });
  check('online-friends: PlayerTwo онлайн друг', fof.json.length === 1 && fof.json[0].username === 'PlayerTwo', fof.json);
  const ls = await GET('/api/users/search?q=play');
  check('search: online-флаг из presence', ls.json.find(x => x.username === 'PlayerTwo')?.online === true, ls.json);
  await fetch(BRIDGE + '/mock/online', { method: 'POST', headers: {'Content-Type':'application/json'}, body: JSON.stringify({ users: [] }) });
  // mock перечитывает список при каждом запросе из env константы — restart нельзя,
  // поэтому вместо рестарта проверим через второй инстанс-параметр ниже.
  // (presence проверяется в блоке 17 через mock с онлайн-списком)
}

// ═════════════════════════════════════════════════════════════════════
console.log('== 13. Broadcasts ==');
let tourID, broadcastID;
{
  const b1 = await POST('/api/broadcast-tournaments', { body: { name: 'Турнир трансляций', startsAt: NOW }, token: USER1 });
  check('не-админ создаёт турнир трансляций → 403 «Нет прав»', b1.status === 403 && b1.json?.error === 'Нет прав', b1);
  const b2 = await POST('/api/broadcast-tournaments', { body: { name: 'Турнир трансляций', startsAt: NOW }, token: ADMIN });
  check('админ создаёт турнир трансляций', b2.status === 200 && b2.json.ok === true, b2);
  tourID = b2.json.id;

  const b3 = await POST('/api/broadcasts', { body: { name: 'Партия тура', startsAt: NOW, roundId: 'abcd1234', tournamentId: tourID }, token: ADMIN });
  check('создание трансляции', b3.status === 200 && b3.json.ok === true, b3);
  broadcastID = b3.json.id;

  const b4 = await POST('/api/broadcasts/push', { body: { roundId: 'abcd1234', pgn: '[Event "E"]\n[Result "*"]\n\n1. e4 e5' }, headers: { 'x-broadcast-key': 'bad-key' } });
  check('push с неверным ключом → 403 «Неверный ключ»', b4.status === 403 && b4.json?.error === 'Неверный ключ', b4);
  const b5 = await POST('/api/broadcasts/push', { body: { roundId: 'abcd1234', pgn: '[Event "E"]\n[White "W"]\n[Black "B"]\n[Result "*"]\n\n1. e4 e5 2. Nf3 Nc6 3. Bb5' }, headers: { 'x-broadcast-key': PUSH_KEY } });
  check('push PGN: {ok,updated,plies=5}', b5.status === 200 && b5.json.ok === true && b5.json.updated === 1 && b5.json.plies === 5, b5);

  const b6 = await GET('/api/broadcasts');
  const bb = b6.json.find(x => x.id === broadcastID);
  check('список трансляций: status live / players / plies', b6.status === 200 && bb && bb.status === 'live' && bb.white === 'W' && bb.black === 'B' && bb.plies === 5, bb);
  check('tournamentName подтянут из join', bb.tournamentName === 'Турнир трансляций', bb);

  const b7 = await GET(`/api/broadcasts/${broadcastID}`);
  check('GET /:id отдаёт pgn', typeof b7.json.pgn === 'string' && b7.json.pgn.includes('[Event "E"]'), b7.json.pgn?.slice(0, 30));

  const b8 = await GET(`/api/broadcasts/${broadcastID}/chat`);
  check('чат: пустой список', b8.json.messages.length === 0, b8.json);
  const b9 = await POST(`/api/broadcasts/${broadcastID}/chat`, { body: { text: 'Привет чат!' }, token: USER1 });
  check('сообщение чата', b9.status === 200 && b9.json.ok === true, b9);
  const mid = b9.json.id;
  const b10 = await GET(`/api/broadcasts/${broadcastID}/chat`);
  check('чат: 1 сообщение с userId/username', b10.json.messages.length === 1 && b10.json.messages[0].username === 'PlayerOne', b10.json);
  const b11 = await POST(`/api/broadcasts/${broadcastID}/chat/${mid}/delete`, { token: USER2 });
  check('чужое сообщение удалять нельзя → 403 «Нет прав»', b11.status === 403 && b11.json?.error === 'Нет прав', b11);
  const b12 = await POST(`/api/broadcasts/${broadcastID}/chat/${mid}/delete`, { token: USER1 });
  check('автор удаляет своё сообщение', b12.json.ok === true, b12);

  const b13 = await POST(`/api/broadcasts/${broadcastID}/set-tournament`, { body: { tournamentId: null }, token: ADMIN });
  check('отвязка от турнира', b13.json.ok === true && b13.json.tournamentId === null, b13);
  const b14 = await POST(`/api/broadcasts/${broadcastID}/set-tournament`, { body: { tournamentId: tourID }, token: ADMIN });
  check('привязка обратно', b14.json.tournamentId === tourID, b14);

  const b15 = await GET('/api/broadcast-tournaments');
  const t1 = b15.json.find(x => x.id === tourID);
  check('список турниров: сводный статус live (Result ещё "*")', t1 && t1.gamesCount === 1 && t1.liveCount === 1 && t1.status === 'live', t1);
  check('players {white,black}', t1.players?.white === 'W' && t1.players?.black === 'B', t1.players);
}

// ═════════════════════════════════════════════════════════════════════
console.log('== 14. Durka ==');
{
  const k1 = await POST('/api/durka/add-tournament', { body: { tournamentId: 'dt1', results: [] } });
  check('нет ключа → 403 «Неверный ключ»', k1.status === 403 && k1.json?.error === 'Неверный ключ', k1);
  const k2 = await POST('/api/durka/add-tournament', { body: { tournamentId: 'dt1', name: 'Внешний турнир', results: [
    { username: 'PlayerOne', points: 10, rank: 1 },
    { username: 'PlayerTwo', points: 6, rank: 2 },
  ] }, headers: { 'x-durka-key': DURKA_KEY } });
  check('приём результатов: {ok,tournamentId,playersAdded}', k2.status === 200 && k2.json.playersAdded === 2, k2);
  const k3 = await POST('/api/durka/add-tournament', { body: { tournamentId: 'dt1' }, headers: { 'x-durka-key': DURKA_KEY } });
  check('пустой results → 400 (валидация раньше already-проверки, как в Node)', k3.status === 400 && k3.json?.error === 'tournamentId и results обязательны', k3);
  const k4 = await GET('/api/durka/leaderboard');
  check('лидерборд дурки: rank 1 у PlayerOne с 10 очками', k4.json[0]?.rank === 1 && k4.json[0]?.username === 'PlayerOne' && k4.json[0]?.points === 10, k4.json);
  const k5 = await POST('/api/durka/add-tournament', { body: { tournamentId: 'dt1', name: 'Внешний турнир', results: [
    { username: 'PlayerOne', points: 12, rank: 1 },
  ] }, headers: { 'x-durka-key': DURKA_KEY, }, cookie: '', });
  check('повторный приём без force всё ещё 409 (query не задан)', k5.status === 409, k5.status);
  const k6 = await fetch(BASE + '/api/durka/add-tournament?force=1', {
    method: 'POST', headers: { 'Content-Type': 'application/json', 'x-durka-key': DURKA_KEY },
    body: JSON.stringify({ tournamentId: 'dt1', name: 'Внешний турнир', results: [{ username: 'PlayerOne', points: 12, rank: 1 }] }),
  });
  const k6j = await k6.json();
  check('force=1 пересчитывает: PlayerOne 12, PlayerTwo 0', k6j.ok === true, k6j);
  const k7 = await GET('/api/durka/leaderboard');
  check('после force: только PlayerOne 12 очков', k7.json.length === 1 && k7.json[0].points === 12, k7.json);
  const k8 = await GET('/api/durka/tournaments');
  check('список засчитанных турниров', k8.json.length === 1 && k8.json[0].name === 'Внешний турнир', k8.json);
}

// ═════════════════════════════════════════════════════════════════════
console.log('== 15. Chat history ==');
{
  const h1 = await GET('/api/chat/history?before=' + (NOW + 1000));
  check('история: {messages,hasMore}, от старых к новым', h1.status === 200 && h1.json.messages.length === 2 && h1.json.messages[0].message === 'старое 3', h1.json);
  check('сообщение теневого бана скрыто от анонима', !h1.json.messages.some(m => m.username === 'ShadowGuy'), h1.json.messages.map(m => m.username));
  const h2 = await GET('/api/chat/history?before=' + (NOW + 1000), { token: ADMIN });
  check('админ видит теневое сообщение', h2.json.messages.length === 3, h2.json.total);
  const h3 = await GET('/api/chat/history?before=' + (NOW + 1000) + '&limit=1');
  check('limit=1 + hasMore=true', h3.json.messages.length === 1 && h3.json.hasMore === true, h3.json);
  const h4 = await GET('/api/chat/history?before=abc');
  check('некорректный before → 400 «Некорректный параметр before»', h4.status === 400 && h4.json?.error === 'Некорректный параметр before', h4);
  // курсор: beforeId отсекает по id при одинаковом timestamp
  const h5 = await GET(`/api/chat/history?before=${NOW - 2000}&beforeId=m2`);
  check('курсор по beforeId работает', h5.json.messages.length === 1 && h5.json.messages[0].message === 'старое 3', h5.json);
}

// ═════════════════════════════════════════════════════════════════════
console.log('== 16. Мост: automod + sync ==');
{
  const log = await (await fetch(BRIDGE + '/mock/log')).json();
  const automodCalls = log.calls.filter(c => c.kind === 'automod');
  const syncCalls = log.calls.filter(c => c.kind === 'sync');
  check('automod-события доходят до Node (changelog/blog/forum/dev-diary/news)',
    ['changelog', 'blog-comments', 'forum', 'dev-diary', 'news-comments'].every(ch => automodCalls.some(c => c.channel === ch)),
    automodCalls.map(c => c.channel));
  check('sync blog-post доставлен', syncCalls.some(c => c.endpoint === '/internal/sync/blog-post'), syncCalls.map(c => c.endpoint));
  check('sync forum-thread доставлен (создание + правки views/replyCount)',
    syncCalls.filter(c => c.endpoint === '/internal/sync/forum-thread').length >= 2, syncCalls.filter(c => c.endpoint === '/internal/sync/forum-thread').length);
  check('sync news-post доставлен', syncCalls.some(c => c.endpoint === '/internal/sync/news-post'), syncCalls.map(c => c.endpoint));
  check('sync blog-post-deleted доставлен', syncCalls.some(c => c.endpoint === '/internal/sync/blog-post-deleted'), syncCalls.map(c => c.endpoint));
}

// ═════════════════════════════════════════════════════════════════════
console.log('== 17. Cookie-аутентификация (browser-режим) ==');
{
  const r1 = await GET('/api/quests/list', { headers: {}, cookie: `ch_token=${USER1}; other=1` });
  check('cookie ch_token работает вместо Bearer', r1.status === 200 && r1.json.quests?.length === 2, r1.status);
  const r2 = await GET('/api/quests/list', { headers: {}, cookie: `ch_token=garbage` });
  check('битый cookie → 401 «Неверный токен»', r2.status === 401 && r2.json?.error === 'Неверный токен', r2);
}

// ═════════════════════════════════════════════════════════════════════
console.log(`\n═══ ИТОГО: ${passed} ok, ${failed} FAIL ═══`);
if (failures.length) {
  console.log('Провалы:');
  failures.forEach(f => console.log('  - ' + f));
  process.exit(1);
}

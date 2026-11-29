// changelog.js — журнал обновлений (/changelog).
//
// ВСЕ API-эндпоинты /api/changelog* ПЕРЕНЕСЕНЫ В GO
// (go-service/internal/api/changelog.go): записи, реакции, просмотры,
// комментарии. Роутинг — nginx-go-location.conf. Схему changelog_* таблиц
// Go создаёт при старте (EnsureChangelogSchema), здесь остаётся идемпотентный
// ensureSchema — чтобы порядок запуска сервисов не имел значения.
//
// Здесь остаётся только HTML-страница /changelog.
//
// • Записи (по месяцам, текст в Markdown) создаёт/правит/удаляет ТОЛЬКО
//   владелец сайта — аккаунт ChessHome (проверка теперь в Go).
// • Реакции, просмотры и комментарии — только от аккаунтов.
// • Просмотр = один аккаунт один раз на запись.

'use strict';

const { app, path, db } = require('./core');

// Схема БД (идемпотентно; основной владелец схемы — Go-сервис)
const SCHEMA_SQL = [
  `CREATE TABLE IF NOT EXISTS changelog_entries (
     id           TEXT PRIMARY KEY,
     title        TEXT   NOT NULL,
     content      TEXT   NOT NULL,
     author       TEXT   NOT NULL,
     published_at BIGINT NOT NULL,
     created_at   BIGINT NOT NULL,
     updated_at   BIGINT
   )`,
  `CREATE INDEX IF NOT EXISTS idx_changelog_entries_pub ON changelog_entries (published_at DESC)`,

  `CREATE TABLE IF NOT EXISTS changelog_reactions (
     entry_id     TEXT   NOT NULL REFERENCES changelog_entries(id) ON DELETE CASCADE,
     username_low TEXT   NOT NULL,
     emoji        TEXT   NOT NULL,
     created_at   BIGINT NOT NULL,
     PRIMARY KEY (entry_id, username_low)
   )`,

  `CREATE TABLE IF NOT EXISTS changelog_views (
     entry_id     TEXT   NOT NULL REFERENCES changelog_entries(id) ON DELETE CASCADE,
     username_low TEXT   NOT NULL,
     created_at   BIGINT NOT NULL,
     PRIMARY KEY (entry_id, username_low)
   )`,

  `CREATE TABLE IF NOT EXISTS changelog_comments (
     id           TEXT PRIMARY KEY,
     entry_id     TEXT   NOT NULL REFERENCES changelog_entries(id) ON DELETE CASCADE,
     username     TEXT   NOT NULL,
     username_low TEXT   NOT NULL,
     content      TEXT   NOT NULL,
     created_at   BIGINT NOT NULL
   )`,
  `CREATE INDEX IF NOT EXISTS idx_changelog_comments_entry ON changelog_comments (entry_id, created_at)`,
  `CREATE INDEX IF NOT EXISTS idx_changelog_comments_user  ON changelog_comments (username_low, created_at)`,
];

let schemaReady = null;
function ensureSchema() {
  if (!schemaReady) {
    schemaReady = (async () => {
      for (const sql of SCHEMA_SQL) await db(sql);
    })().catch(e => { schemaReady = null; throw e; });
  }
  return schemaReady;
}
ensureSchema().catch(e => console.error('[Changelog] schema:', e.message));


// Страница
app.get('/changelog', (req, res) => res.sendFile(path.join(__dirname, '../public/changelog.html')));


module.exports = { ensureSchema };

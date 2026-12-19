// changelog.go — порт server/changelog.js (13 API-эндпоинтов).
// HTML-страница /changelog остаётся в Node.js. Записи создаёт/правит/удаляет
// ТОЛЬКО владелец сайта (аккаунт chesshome); реакции/просмотры/комментарии —
// только от аккаунтов. Тексты ошибок и статусы совпадают с Node 1:1.
package api

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"chesshome-go/internal/auth"
	"chesshome-go/internal/moderation"
	"chesshome-go/internal/platform"
	"chesshome-go/internal/shared"
)

const (
	changelogOwner      = "chesshome"
	changelogTitleMax   = 100
	changelogContentMax = 30000
	changelogCommentMax = 500
	changelogPerPage    = 20
	changelogPerDay     = 10
	changelogEntriesMax = 200
)

var changelogEmojis = []string{"👍", "❤️", "🔥", "😂", "🤯"}

// EnsureChangelogSchema — те же CREATE TABLE IF NOT EXISTS, что в changelog.js.
// Возвращает ошибку: сервис не должен стартовать с отсутствующими таблицами.
func EnsureChangelogSchema(ctx context.Context) error {
	var firstErr error
	for _, ddl := range []string{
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
	} {
		if _, err := platform.Exec(ctx, ddl); err != nil {
			logErr("[Changelog] schema:", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func (s *API) isChangelogOwner(username string) bool {
	return username != "" && auth.Lower(username) == changelogOwner
}

// viewerName — логин из токена, если он есть и валиден (для публичных GET).
func (s *API) viewerName(r *http.Request) string {
	c := s.Auth.Verify(r)
	if c == nil {
		return ""
	}
	return auth.Lower(c.Username)
}

type changelogEntryRow struct {
	ID          string
	Title       string
	Author      string
	PublishedAt int64
	UpdatedAt   *int64
	Views       int64
	Comments    int64
}

const changelogEntrySelect = `
  SELECT e.id, e.title, e.author, e.published_at, e.updated_at,
         (SELECT COUNT(*) FROM changelog_views v WHERE v.entry_id = e.id) AS views,
         (SELECT COUNT(*) FROM changelog_comments c
            WHERE c.entry_id = e.id AND c.username_low <> ALL($1::text[])) AS comments
  FROM changelog_entries e`

func changelogMapEntry(row changelogEntryRow, reacts map[string]map[string]int, mine map[string]string) map[string]any {
	var updatedAt any
	if row.UpdatedAt != nil {
		updatedAt = *row.UpdatedAt
	}
	r := reacts[row.ID]
	if r == nil {
		r = map[string]int{}
	}
	// myEmoji: mine[row.id] || null — пустая строка сериализуется как null.
	var myEmoji any
	if mine[row.ID] != "" {
		myEmoji = mine[row.ID]
	}
	return map[string]any{
		"id": row.ID, "title": row.Title, "author": row.Author,
		"publishedAt": row.PublishedAt, "updatedAt": updatedAt,
		"views": row.Views, "comments": row.Comments,
		"reactions": r, "myEmoji": myEmoji,
	}
}

func changelogReactionCounts(ctx context.Context, ids []string) (map[string]map[string]int, error) {
	out := map[string]map[string]int{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := platform.Query(ctx,
		`SELECT entry_id, emoji, COUNT(*) AS cnt FROM changelog_reactions WHERE entry_id = ANY($1::text[]) GROUP BY entry_id, emoji`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var entryID, emoji string
		var cnt int
		if err := rows.Scan(&entryID, &emoji, &cnt); err != nil {
			return nil, err
		}
		if out[entryID] == nil {
			out[entryID] = map[string]int{}
		}
		out[entryID][emoji] = cnt
	}
	return out, rows.Err()
}

func changelogMyReactions(ctx context.Context, ids []string, userLow string) (map[string]string, error) {
	out := map[string]string{}
	if userLow == "" || len(ids) == 0 {
		return out, nil
	}
	rows, err := platform.Query(ctx,
		`SELECT entry_id, emoji FROM changelog_reactions WHERE username_low = $1 AND entry_id = ANY($2::text[])`, userLow, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var entryID, emoji string
		if err := rows.Scan(&entryID, &emoji); err != nil {
			return nil, err
		}
		out[entryID] = emoji
	}
	return out, rows.Err()
}

func (s *API) registerChangelog(mux *http.ServeMux) {
	writeLimit := platform.RateLimit(s.Limiter.ChangelogW, "")

	mux.HandleFunc("GET /api/changelog", s.handleChangelogList)
	mux.HandleFunc("GET /api/changelog/{id}", s.handleChangelogGet)

	mux.Handle("POST /api/changelog", writeLimit(s.AuthMiddlewareWrap(http.HandlerFunc(s.handleChangelogCreate))))
	mux.Handle("PUT /api/changelog/{id}", writeLimit(s.AuthMiddlewareWrap(http.HandlerFunc(s.handleChangelogUpdate))))
	mux.Handle("POST /api/changelog/{id}/update", writeLimit(s.AuthMiddlewareWrap(http.HandlerFunc(s.handleChangelogUpdate))))
	mux.Handle("DELETE /api/changelog/{id}", writeLimit(s.AuthMiddlewareWrap(http.HandlerFunc(s.handleChangelogDelete))))
	mux.Handle("POST /api/changelog/{id}/delete", writeLimit(s.AuthMiddlewareWrap(http.HandlerFunc(s.handleChangelogDelete))))

	mux.Handle("POST /api/changelog/{id}/view", s.AuthMiddlewareWrap(http.HandlerFunc(s.handleChangelogView)))
	mux.Handle("POST /api/changelog/{id}/reactions", writeLimit(s.AuthMiddlewareWrap(http.HandlerFunc(s.handleChangelogReact))))

	mux.HandleFunc("GET /api/changelog/{id}/comments", s.handleChangelogComments)
	mux.Handle("POST /api/changelog/{id}/comments", writeLimit(s.AuthMiddlewareWrap(http.HandlerFunc(s.handleChangelogCommentCreate))))
	mux.Handle("DELETE /api/changelog/comments/{commentId}", writeLimit(s.AuthMiddlewareWrap(http.HandlerFunc(s.handleChangelogCommentDelete))))
	mux.Handle("POST /api/changelog/comments/{commentId}/delete", writeLimit(s.AuthMiddlewareWrap(http.HandlerFunc(s.handleChangelogCommentDelete))))
}

// AuthMiddlewareWrap навешивает полный authMiddleware на http.HandlerFunc.
func (s *API) AuthMiddlewareWrap(h http.Handler) http.Handler {
	return auth.AuthMiddleware(s.Cfg.JWTSecret)(h)
}

// requireChangelogOwner — порт requireOwner: владелец или 403 (nil).
func (s *API) requireChangelogOwner(w http.ResponseWriter, r *http.Request) *auth.User {
	claims := auth.UserFromCtx(r)
	u, err := auth.GetUser(r.Context(), auth.Lower(claims.Username))
	if err != nil || u == nil || !s.isChangelogOwner(u.Username) {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Публиковать обновления может только владелец сайта"})
		return nil
	}
	return u
}

// parsePublishedAt — undefined/null/” → Number-семантика; вне [2020-01-01, now+31д] → null.
func changelogParsePublishedAt(v any) (int64, bool) {
	if v == nil {
		return now().UnixMilli(), true
	}
	n, ok := jsNumber(v)
	if !ok || n != n { // NaN-проверка
		return 0, false
	}
	if n < float64(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()) ||
		n > float64(now().Add(31*24*3600*1000*time.Millisecond).UnixMilli()) {
		return 0, false
	}
	return int64(n + 0.5), true // Math.round
}

func changelogValidateEntry(title, content string, publishedAt any) (string, string, int64, bool) {
	title = strings.TrimSpace(title)
	content = strings.TrimSpace(content)
	if title == "" {
		return "", "", 0, false
	}
	if len([]rune(title)) > changelogTitleMax {
		return "", "", 0, false
	}
	if content == "" {
		return "", "", 0, false
	}
	if len([]rune(content)) > changelogContentMax {
		return "", "", 0, false
	}
	pa, ok := changelogParsePublishedAt(publishedAt)
	return title, content, pa, ok
}

func (s *API) handleChangelogList(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := dbCtx(r)
	defer cancel()
	viewer := s.viewerName(r)
	hidden := moderation.CommentExclusions(ctx, s.Auth.Verify(r), "all")

	// Будущие записи не публикуются: creation позволял publishedAt до 31
	// дня вперёд, но список не фильтровал их по времени.
	isOwner := s.isChangelogOwner(s.viewerName(r))
	listSQL := changelogEntrySelect + " WHERE e.published_at <= $2 ORDER BY e.published_at DESC, e.created_at DESC LIMIT " + strconv.Itoa(changelogEntriesMax)
	if isOwner {
		listSQL = changelogEntrySelect + " ORDER BY e.published_at DESC, e.created_at DESC LIMIT " + strconv.Itoa(changelogEntriesMax)
		rows, err := platform.Query(ctx, listSQL, hidden)
		if err != nil {
			logErr("[Changelog]", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
			return
		}
		s.scanChangelogRows(w, r, ctx, rows, viewer)
		return
	}
	rows, err := platform.Query(ctx, listSQL, hidden, now().UnixMilli())
	if err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	s.scanChangelogRows(w, r, ctx, rows, viewer)
}

// scanChangelogRows — общая часть списка: скан строк + реакции + ответ.
func (s *API) scanChangelogRows(w http.ResponseWriter, r *http.Request, ctx context.Context, rows *sql.Rows, viewer string) {
	var list []changelogEntryRow
	var ids []string
	for rows.Next() {
		var e changelogEntryRow
		var updatedAt sql.NullInt64
		if err := rows.Scan(&e.ID, &e.Title, &e.Author, &e.PublishedAt, &updatedAt, &e.Views, &e.Comments); err != nil {
			rows.Close()
			logErr("[Changelog] scan:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
			return
		}
		if updatedAt.Valid {
			v := updatedAt.Int64
			e.UpdatedAt = &v
		}
		list = append(list, e)
		ids = append(ids, e.ID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		logErr("[Changelog] rows:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	reacts, err1 := changelogReactionCounts(ctx, ids)
	mine, err2 := changelogMyReactions(ctx, ids, viewer)
	if err := firstNonNil(err1, err2); err != nil {
		logErr("[Changelog] reactions:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	entries := make([]map[string]any, 0, len(list))
	for _, e := range list {
		entries = append(entries, changelogMapEntry(e, reacts, mine))
	}
	if len(entries) > 0 {
		var content string
		if err := platform.QueryRow(ctx, `SELECT content FROM changelog_entries WHERE id = $1`, entries[0]["id"]).Scan(&content); err == nil {
			entries[0]["content"] = content
		} else {
			entries[0]["content"] = ""
		}
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, map[string]any{
		"entries": entries,
		"isOwner": s.isChangelogOwner(viewer),
	})
}

func (s *API) handleChangelogGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !shared.IsUUID(id) {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Запись не найдена"})
		return
	}
	ctx, cancel := dbCtx(r)
	defer cancel()
	viewer := s.viewerName(r)
	hidden := moderation.CommentExclusions(ctx, s.Auth.Verify(r), "all")

	var e changelogEntryRow
	var updatedAt sql.NullInt64
	err := platform.QueryRow(ctx, changelogEntrySelect+" WHERE e.id = $2", hidden, id).
		Scan(&e.ID, &e.Title, &e.Author, &e.PublishedAt, &updatedAt, &e.Views, &e.Comments)
	if err == sql.ErrNoRows {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Запись не найдена"})
		return
	}
	if err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	if updatedAt.Valid {
		v := updatedAt.Int64
		e.UpdatedAt = &v
	}
	reacts, err1 := changelogReactionCounts(ctx, []string{id})
	mine, err2 := changelogMyReactions(ctx, []string{id}, viewer)
	var content string
	err3 := platform.QueryRow(ctx, `SELECT content FROM changelog_entries WHERE id = $1`, id).Scan(&content)
	if err := firstNonNil(err1, err2, err3); err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	entry := changelogMapEntry(e, reacts, mine)
	entry["content"] = content
	platform.WriteJSONGzip(w, r, http.StatusOK, entry)
}

type changelogEntryBody struct {
	Title       string `json:"title"`
	Content     string `json:"content"`
	PublishedAt any    `json:"publishedAt"`
}

func (s *API) handleChangelogCreate(w http.ResponseWriter, r *http.Request) {
	owner := s.requireChangelogOwner(w, r)
	if owner == nil {
		return
	}
	var body changelogEntryBody
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	title, content, pa, ok := changelogValidateEntry(body.Title, body.Content, body.PublishedAt)
	if !ok {
		// Точная ошибка из validateEntryBody (в порядке проверок).
		t := strings.TrimSpace(body.Title)
		c := strings.TrimSpace(body.Content)
		switch {
		case t == "":
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Введите название (например, «Сентябрь 2026»)"})
		case len([]rune(t)) > changelogTitleMax:
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Название не длиннее 100 символов"})
		case c == "":
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Введите текст обновления"})
		case len([]rune(c)) > changelogContentMax:
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Текст не длиннее 30000 символов"})
		default:
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Некорректная дата публикации"})
		}
		return
	}
	ctx, cancel := dbCtx(r)
	defer cancel()
	id := uuid.NewString()
	if _, err := platform.Exec(ctx,
		`INSERT INTO changelog_entries (id, title, content, author, published_at, created_at) VALUES ($1,$2,$3,$4,$5,$6)`,
		id, title, content, owner.Username, pa, now().UnixMilli()); err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	auth.LogAdminAction(context.Background(), owner.Username, "changelog_create", id, map[string]any{"title": title})
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *API) handleChangelogUpdate(w http.ResponseWriter, r *http.Request) {
	owner := s.requireChangelogOwner(w, r)
	if owner == nil {
		return
	}
	id := r.PathValue("id")
	if !shared.IsUUID(id) {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Запись не найдена"})
		return
	}
	var body changelogEntryBody
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	title, content, pa, ok := changelogValidateEntry(body.Title, body.Content, body.PublishedAt)
	if !ok {
		t := strings.TrimSpace(body.Title)
		c := strings.TrimSpace(body.Content)
		switch {
		case t == "":
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Введите название (например, «Сентябрь 2026»)"})
		case len([]rune(t)) > changelogTitleMax:
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Название не длиннее 100 символов"})
		case c == "":
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Введите текст обновления"})
		case len([]rune(c)) > changelogContentMax:
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Текст не длиннее 30000 символов"})
		default:
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Некорректная дата публикации"})
		}
		return
	}
	ctx, cancel := dbCtx(r)
	defer cancel()
	res, err := platform.Exec(ctx,
		`UPDATE changelog_entries SET title=$1, content=$2, published_at=$3, updated_at=$4 WHERE id=$5`,
		title, content, pa, now().UnixMilli(), id)
	if err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Запись не найдена"})
		return
	}
	auth.LogAdminAction(context.Background(), owner.Username, "changelog_update", id, map[string]any{"title": title})
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *API) handleChangelogDelete(w http.ResponseWriter, r *http.Request) {
	owner := s.requireChangelogOwner(w, r)
	if owner == nil {
		return
	}
	id := r.PathValue("id")
	if !shared.IsUUID(id) {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Запись не найдена"})
		return
	}
	ctx, cancel := dbCtx(r)
	defer cancel()
	res, err := platform.Exec(ctx, `DELETE FROM changelog_entries WHERE id = $1`, id) // реакции/просмотры/комментарии — каскадом
	if err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Запись не найдена"})
		return
	}
	auth.LogAdminAction(context.Background(), owner.Username, "changelog_delete", id, map[string]any{})
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *API) handleChangelogView(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !shared.IsUUID(id) {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Запись не найдена"})
		return
	}
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()
	var exists string
	err := platform.QueryRow(ctx, `SELECT 1 FROM changelog_entries WHERE id = $1`, id).Scan(&exists)
	if err == sql.ErrNoRows {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Запись не найдена"})
		return
	}
	if err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	if _, err := platform.Exec(ctx,
		`INSERT INTO changelog_views (entry_id, username_low, created_at) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`,
		id, auth.Lower(claims.Username), now().UnixMilli()); err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	var n int
	if err := platform.QueryRow(ctx, `SELECT COUNT(*) AS n FROM changelog_views WHERE entry_id = $1`, id).Scan(&n); err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "views": n})
}

func (s *API) handleChangelogReact(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Emoji string `json:"emoji"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	allowed := false
	for _, e := range changelogEmojis {
		if e == body.Emoji {
			allowed = true
		}
	}
	if !allowed {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Недопустимый эмодзи"})
		return
	}
	id := r.PathValue("id")
	if !shared.IsUUID(id) {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Запись не найдена"})
		return
	}
	claims := auth.UserFromCtx(r)
	low := auth.Lower(claims.Username)
	ctx, cancel := dbCtx(r)
	defer cancel()
	var exists string
	err := platform.QueryRow(ctx, `SELECT 1 FROM changelog_entries WHERE id = $1`, id).Scan(&exists)
	if err == sql.ErrNoRows {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Запись не найдена"})
		return
	}
	if err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}

	var cur string
	err = platform.QueryRow(ctx, `SELECT emoji FROM changelog_reactions WHERE entry_id=$1 AND username_low=$2`, id, low).Scan(&cur)
	switch {
	case err == nil && cur == body.Emoji:
		if _, err := platform.Exec(ctx, `DELETE FROM changelog_reactions WHERE entry_id=$1 AND username_low=$2`, id, low); err != nil {
			logErr("[Changelog]", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
			return
		}
	default:
		if _, err := platform.Exec(ctx,
			`INSERT INTO changelog_reactions (entry_id, username_low, emoji, created_at) VALUES ($1,$2,$3,$4)
                         ON CONFLICT (entry_id, username_low) DO UPDATE SET emoji = EXCLUDED.emoji`,
			id, low, body.Emoji, now().UnixMilli()); err != nil {
			logErr("[Changelog]", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
			return
		}
	}
	counts, err1 := changelogReactionCounts(ctx, []string{id})
	mine, err2 := changelogMyReactions(ctx, []string{id}, low)
	if err := firstNonNil(err1, err2); err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	c := counts[id]
	if c == nil {
		c = map[string]int{}
	}
	// myEmoji: mine[id] || null — как в Node.
	var myEmoji any
	if mine[id] != "" {
		myEmoji = mine[id]
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "counts": c, "myEmoji": myEmoji})
}

func (s *API) handleChangelogComments(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !shared.IsUUID(id) {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Запись не найдена"})
		return
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	offset := (page - 1) * changelogPerPage

	ctx, cancel := dbCtx(r)
	defer cancel()
	// Комментарии забаненных и тенево-забаненных видит только их автор и админы.
	hidden := moderation.CommentExclusions(ctx, s.Auth.Verify(r), "all")

	var total int
	if err := platform.QueryRow(ctx,
		`SELECT COUNT(*) AS n FROM changelog_comments WHERE entry_id=$1 AND username_low <> ALL($2::text[])`,
		id, hidden).Scan(&total); err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	rows, err := platform.Query(ctx,
		`SELECT id, username, content, created_at FROM changelog_comments
                 WHERE entry_id=$1 AND username_low <> ALL($2::text[])
                 ORDER BY created_at ASC LIMIT $3 OFFSET $4`,
		id, hidden, changelogPerPage, offset)
	if err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	defer rows.Close()
	comments := []map[string]any{}
	for rows.Next() {
		var cid, username, content string
		var createdAt int64
		if err := rows.Scan(&cid, &username, &content, &createdAt); err != nil {
			logErr("[Changelog]", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
			return
		}
		comments = append(comments, map[string]any{
			"id": cid, "username": username, "content": content, "createdAt": createdAt,
		})
	}
	totalPages := (total + changelogPerPage - 1) / changelogPerPage
	if totalPages < 1 {
		totalPages = 1
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, map[string]any{
		"comments": comments, "total": total, "page": page, "totalPages": totalPages,
	})
}

func (s *API) handleChangelogCommentCreate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !shared.IsUUID(id) {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Запись не найдена"})
		return
	}
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()
	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil {
		platform.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "Не авторизован"})
		return
	}

	var body struct {
		Content string `json:"content"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	content := strings.TrimSpace(body.Content)
	if content == "" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Пустой комментарий"})
		return
	}
	if len([]rune(content)) > changelogCommentMax {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Комментарий не длиннее 500 символов"})
		return
	}

	var exists string
	if err := platform.QueryRow(ctx, `SELECT 1 FROM changelog_entries WHERE id = $1`, id).Scan(&exists); err == sql.ErrNoRows {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Запись не найдена"})
		return
	} else if err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}

	low := auth.Lower(user.Username)
	var n int
	if err := platform.QueryRow(ctx,
		`SELECT COUNT(*) AS n FROM changelog_comments WHERE username_low=$1 AND created_at > $2`,
		low, now().UnixMilli()-24*3600*1000).Scan(&n); err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	if n >= changelogPerDay {
		platform.WriteJSON(w, http.StatusTooManyRequests, map[string]any{"error": "Лимит 10 комментариев в сутки исчерпан"})
		return
	}

	// Автомод-мост: движок живёт в Node, событие доставляем по внутреннему
	// эндпоинту (см. internal/bridge). Бан/теневой бан человеку не сообщаем —
	// комментарий публикуется, но видит его только он сам и админы.
	s.Bridge.AutomodRecord(bridgeEvent(user.Username, "changelog", content))

	cid := uuid.NewString()
	ts := now().UnixMilli()
	if _, err := platform.Exec(ctx,
		`INSERT INTO changelog_comments (id, entry_id, username, username_low, content, created_at) VALUES ($1,$2,$3,$4,$5,$6)`,
		cid, id, user.Username, low, content, ts); err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "id": cid, "username": user.Username, "content": content, "createdAt": ts})
}

func (s *API) handleChangelogCommentDelete(w http.ResponseWriter, r *http.Request) {
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()
	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil {
		platform.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "Не авторизован"})
		return
	}
	cid := r.PathValue("commentId")
	var ownerLow string
	err = platform.QueryRow(ctx, `SELECT username_low FROM changelog_comments WHERE id = $1`, cid).Scan(&ownerLow)
	if err == sql.ErrNoRows {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Комментарий не найден"})
		return
	}
	if err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	mine := ownerLow == auth.Lower(user.Username)
	if !mine && !s.isChangelogOwner(user.Username) && !auth.IsSiteAdminName(r.Context(), user.Username) && user.Role != "admin" {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нет прав"})
		return
	}
	if _, err := platform.Exec(ctx, `DELETE FROM changelog_comments WHERE id = $1`, cid); err != nil {
		logErr("[Changelog]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	if !mine {
		auth.LogAdminAction(context.Background(), user.Username, "changelog_comment_delete", ownerLow, map[string]any{"commentId": cid})
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

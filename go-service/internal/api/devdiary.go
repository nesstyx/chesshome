// devdiary.go — порт server/routes/dev-diary.js (11 эндпоинтов).
package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"chesshome-go/internal/auth"
	"chesshome-go/internal/moderation"
	"chesshome-go/internal/platform"
)

var devDiaryEmojis = []string{"👍", "❤️", "🔥", "😂", "🤯"}

func (s *API) registerDevDiary(mux *http.ServeMux) {
	authMw := auth.AuthMiddleware(s.Cfg.JWTSecret)

	mux.HandleFunc("GET /api/dev-diary", s.handleDevDiaryList)
	mux.Handle("POST /api/dev-diary", authMw(http.HandlerFunc(s.handleDevDiaryCreate)))
	mux.Handle("DELETE /api/dev-diary/{id}", authMw(http.HandlerFunc(s.handleDevDiaryDelete)))
	mux.Handle("POST /api/dev-diary/{id}/delete", authMw(http.HandlerFunc(s.handleDevDiaryDelete)))
	mux.HandleFunc("GET /api/dev-diary/{entryId}/reactions", s.handleDevDiaryReactionsGet)
	mux.Handle("POST /api/dev-diary/{entryId}/reactions", authMw(http.HandlerFunc(s.handleDevDiaryReact)))
	mux.HandleFunc("GET /api/dev-diary/{entryId}/comments", s.handleDevDiaryComments)
	mux.Handle("POST /api/dev-diary/{entryId}/comments", authMw(http.HandlerFunc(s.handleDevDiaryCommentCreate)))
	mux.Handle("DELETE /api/dev-diary/comments/{commentId}", authMw(http.HandlerFunc(s.handleDevDiaryCommentDelete)))
	mux.Handle("POST /api/dev-diary/comments/{commentId}/delete", authMw(http.HandlerFunc(s.handleDevDiaryCommentDelete)))
	mux.Handle("POST /api/admin/dev-diary-comment-ban", authMw(http.HandlerFunc(s.handleDevDiaryCommentBan)))
}

func (s *API) handleDevDiaryList(w http.ResponseWriter, r *http.Request) {
	page := parseIntQuery(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	limit := parseIntQuery(r.URL.Query().Get("limit"))
	if limit < 1 {
		limit = 20
	}
	if limit > 20 {
		limit = 20
	}
	offset := (page - 1) * limit
	sortDir := "DESC"
	if r.URL.Query().Get("sort") == "asc" {
		sortDir = "ASC"
	}

	ctx, cancel := dbCtx(r)
	defer cancel()
	var total int
	if err := platform.QueryRow(ctx, `SELECT COUNT(*) AS total FROM dev_diary`).Scan(&total); err != nil {
		logErr("[DevDiary]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	rows, err := platform.Query(ctx, `
		SELECT id, author, title, content, created_at
		FROM dev_diary
		ORDER BY created_at `+sortDir+`
		LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		logErr("[DevDiary]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	defer rows.Close()
	entries := []map[string]any{}
	for rows.Next() {
		var id, author, title, content string
		var createdAt int64
		if err := rows.Scan(&id, &author, &title, &content, &createdAt); err != nil {
			logErr("[DevDiary] scan:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
		entries = append(entries, map[string]any{
			"id": id, "author": author, "title": title, "content": content, "createdAt": createdAt,
		})
	}
	totalPages := (total + limit - 1) / limit
	platform.WriteJSONGzip(w, r, http.StatusOK, map[string]any{
		"entries": entries, "total": total, "page": page, "totalPages": totalPages,
	})
}

func (s *API) handleDevDiaryCreate(w http.ResponseWriter, r *http.Request) {
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()
	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil || user.Role != "admin" {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Только администраторы могут добавлять записи"})
		return
	}
	var body struct {
		Title   string `json:"title"`
		Content string `json:"content"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	if body.Title == "" || body.Content == "" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Заполните заголовок и текст"})
		return
	}
	if len([]rune(body.Title)) > 100 {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Заголовок не длиннее 100 символов"})
		return
	}
	if len([]rune(body.Content)) > 2000 {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Текст не длиннее 2000 символов"})
		return
	}
	id := uuid.NewString()
	if _, err := platform.Exec(ctx,
		`INSERT INTO dev_diary (id, author, title, content, created_at) VALUES ($1,$2,$3,$4,$5)`,
		id, user.Username, strings.TrimSpace(body.Title), strings.TrimSpace(body.Content), now().UnixMilli()); err != nil {
		logErr("[DevDiary]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *API) handleDevDiaryDelete(w http.ResponseWriter, r *http.Request) {
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()
	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil || user.Role != "admin" {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Доступ запрещён"})
		return
	}
	if _, err := platform.Exec(ctx, `DELETE FROM dev_diary WHERE id = $1`, r.PathValue("id")); err != nil {
		logErr("[DevDiary DELETE]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка удаления записи: " + err.Error()})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *API) handleDevDiaryReactionsGet(w http.ResponseWriter, r *http.Request) {
	entryID := r.PathValue("entryId")
	ctx, cancel := dbCtx(r)
	defer cancel()
	rows, err := platform.Query(ctx,
		`SELECT emoji, COUNT(*) AS cnt FROM dev_diary_reactions WHERE entry_id=$1 GROUP BY emoji`, entryID)
	if err != nil {
		logErr("[DevDiary]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var emoji string
		var cnt int
		if rows.Scan(&emoji, &cnt) == nil {
			counts[emoji] = cnt
		}
	}
	myEmoji := ""
	if tok := s.Auth.Verify(r); tok != nil {
		var e string
		if platform.QueryRow(ctx,
			`SELECT emoji FROM dev_diary_reactions WHERE entry_id=$1 AND username_low=$2`,
			entryID, auth.Lower(tok.Username)).Scan(&e) == nil {
			myEmoji = e
		}
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"counts": counts, "myEmoji": myEmoji})
}

func (s *API) handleDevDiaryReact(w http.ResponseWriter, r *http.Request) {
	entryID := r.PathValue("entryId")
	var body struct {
		Emoji string `json:"emoji"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	allowed := false
	for _, e := range devDiaryEmojis {
		if e == body.Emoji {
			allowed = true
		}
	}
	if !allowed {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Недопустимый эмодзи"})
		return
	}
	claims := auth.UserFromCtx(r)
	usernameLow := auth.Lower(claims.Username)
	ctx, cancel := dbCtx(r)
	defer cancel()

	var existing string
	err := platform.QueryRow(ctx,
		`SELECT emoji FROM dev_diary_reactions WHERE entry_id=$1 AND username_low=$2`,
		entryID, usernameLow).Scan(&existing)
	if err == nil {
		if existing == body.Emoji {
			if _, err := platform.Exec(ctx,
				`DELETE FROM dev_diary_reactions WHERE entry_id=$1 AND username_low=$2`, entryID, usernameLow); err != nil {
				platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
				return
			}
			platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": true})
			return
		}
		if _, err := platform.Exec(ctx,
			`UPDATE dev_diary_reactions SET emoji=$1 WHERE entry_id=$2 AND username_low=$3`, body.Emoji, entryID, usernameLow); err != nil {
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
		platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "replaced": true})
		return
	}
	if _, err := platform.Exec(ctx,
		`INSERT INTO dev_diary_reactions (entry_id, username_low, emoji, created_at) VALUES ($1,$2,$3,$4)`,
		entryID, usernameLow, body.Emoji, now().UnixMilli()); err != nil {
		logErr("[DevDiary]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *API) handleDevDiaryComments(w http.ResponseWriter, r *http.Request) {
	entryID := r.PathValue("entryId")
	page := parseIntQuery(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	limit := 20
	offset := (page - 1) * limit

	ctx, cancel := dbCtx(r)
	defer cancel()
	// Забаненные / теневые / «забаненные в дневнике» видны только себе и админам.
	hidden := moderation.CommentExclusions(ctx, s.Auth.Verify(r), "diary")

	var total int
	if err := platform.QueryRow(ctx,
		`SELECT COUNT(*) AS total FROM dev_diary_comments WHERE entry_id=$1 AND username_low <> ALL($2::text[])`,
		entryID, hidden).Scan(&total); err != nil {
		logErr("[DevDiary]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	rows, err := platform.Query(ctx, `
		SELECT id, entry_id, username, content, created_at
		FROM dev_diary_comments WHERE entry_id=$1 AND username_low <> ALL($4::text[])
		ORDER BY created_at ASC LIMIT $2 OFFSET $3`,
		entryID, limit, offset, hidden)
	if err != nil {
		logErr("[DevDiary]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	defer rows.Close()
	comments := []map[string]any{}
	for rows.Next() {
		var id, entryCol, username, content string
		var createdAt int64
		if err := rows.Scan(&id, &entryCol, &username, &content, &createdAt); err != nil {
			logErr("[DevDiary] scan:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
		comments = append(comments, map[string]any{
			"id": id, "username": username, "content": content, "createdAt": createdAt,
		})
	}
	totalPages := (total + limit - 1) / limit
	platform.WriteJSONGzip(w, r, http.StatusOK, map[string]any{
		"comments": comments, "total": total, "page": page, "totalPages": totalPages,
	})
}

func (s *API) handleDevDiaryCommentCreate(w http.ResponseWriter, r *http.Request) {
	entryID := r.PathValue("entryId")
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()
	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil {
		platform.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "Не авторизован"})
		return
	}
	// Лимит 5 в сутки (скользящие 24ч, как в Node).
	dayStart := now().UnixMilli() - 24*60*60*1000
	var cnt int
	if err := platform.QueryRow(ctx,
		`SELECT COUNT(*) AS cnt FROM dev_diary_comments WHERE username_low=$1 AND created_at > $2`,
		auth.Lower(user.Username), dayStart).Scan(&cnt); err != nil {
		logErr("[DevDiary]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	if cnt >= 5 {
		platform.WriteJSON(w, http.StatusTooManyRequests, map[string]any{"error": "Лимит 5 комментариев в сутки исчерпан"})
		return
	}
	var body struct {
		Content string `json:"content"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	if strings.TrimSpace(body.Content) == "" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Пустой комментарий"})
		return
	}
	if len([]rune(body.Content)) > 500 {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Комментарий не длиннее 500 символов"})
		return
	}

	s.Bridge.AutomodRecord(bridgeEvent(user.Username, "dev-diary", body.Content))
	id := uuid.NewString()
	ts := now().UnixMilli()
	if _, err := platform.Exec(ctx,
		`INSERT INTO dev_diary_comments (id, entry_id, username, username_low, content, created_at) VALUES ($1,$2,$3,$4,$5,$6)`,
		id, entryID, user.Username, auth.Lower(user.Username), strings.TrimSpace(body.Content), ts); err != nil {
		logErr("[DevDiary]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "id": id, "username": user.Username, "content": strings.TrimSpace(body.Content), "createdAt": ts,
	})
}

func (s *API) handleDevDiaryCommentDelete(w http.ResponseWriter, r *http.Request) {
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()
	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil || user.Role != "admin" {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нет прав"})
		return
	}
	if _, err := platform.Exec(ctx, `DELETE FROM dev_diary_comments WHERE id=$1`, r.PathValue("commentId")); err != nil {
		logErr("[DevDiary]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *API) handleDevDiaryCommentBan(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Action   string `json:"action"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	// requireAdmin-обёртка из Node (роль admin).
	if _, ok := auth.RequireAdmin(w, r); !ok {
		return
	}
	claims := auth.UserFromCtx(r)
	if body.Username == "" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "username обязателен"})
		return
	}
	ulow := auth.Lower(body.Username)
	ctx, cancel := dbCtx(r)
	defer cancel()
	if body.Action == "ban" {
		if _, err := platform.Exec(ctx,
			`INSERT INTO dev_diary_comment_bans (username_low, created_at) VALUES ($1,$2) ON CONFLICT DO NOTHING`,
			ulow, now().UnixMilli()); err != nil {
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
	} else {
		if _, err := platform.Exec(ctx, `DELETE FROM dev_diary_comment_bans WHERE username_low=$1`, ulow); err != nil {
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
	}
	// Бан сбрасывает кэш «кого прятать» в Node (invalidateModSets там не нужен —
	// modSets и так обновляется раз в 15с; diary-набор заберётся из БД).
	auth.LogAdminAction(context.Background(), claims.Username,
		"dev_diary_comment_"+func() string {
			if body.Action == "ban" {
				return "ban"
			}
			return "unban"
		}(),
		body.Username, map[string]any{})
	moderation.Invalidate()
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

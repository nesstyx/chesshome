// forum.go — порт server/routes/forum.js (10 API-эндпоинтов).
// Темы/ответы читаются из БД (в Node — память forumThreads/forumReplies);
// каждая запись зеркалируется в кэш Node через internal-мост — BotModerator
// и счётчики просмотров продолжают работать как раньше.
package api

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"

	"chesshome-go/internal/auth"
	"chesshome-go/internal/moderation"
	"chesshome-go/internal/platform"
	"chesshome-go/internal/shared"
)

type ForumThread struct {
	ID             string
	Slug           string
	Author         string
	AuthorID       *string
	Title          string
	Body           string
	CreatedAt      int64
	LastActivityAt int64
	ReplyCount     int
	Views          int
}

type ForumReply struct {
	ID        string
	ThreadID  string
	Author    string
	AuthorID  *string
	Body      string
	CreatedAt int64

	// декорации из forum_reply_reactions (не хранятся в таблице forum_replies)
	reactionsMap map[string]int
	myReaction   string
}

const forumThreadColumns = `id, slug, author, author_id, title, body, created_at, last_activity_at, reply_count, views`
const forumReplyColumns = `id, thread_id, author, author_id, body, created_at`

func scanForumThread(rows *sql.Rows) (ForumThread, error) {
	var t ForumThread
	var authorID sql.NullString
	err := rows.Scan(&t.ID, &t.Slug, &t.Author, &authorID, &t.Title, &t.Body, &t.CreatedAt, &t.LastActivityAt, &t.ReplyCount, &t.Views)
	if err != nil {
		return t, err
	}
	if authorID.Valid {
		v := authorID.String
		t.AuthorID = &v
	}
	return t, nil
}

func scanForumReply(rows *sql.Rows) (ForumReply, error) {
	var rr ForumReply
	var authorID sql.NullString
	err := rows.Scan(&rr.ID, &rr.ThreadID, &rr.Author, &authorID, &rr.Body, &rr.CreatedAt)
	if err != nil {
		return rr, err
	}
	if authorID.Valid {
		v := authorID.String
		rr.AuthorID = &v
	}
	return rr, nil
}

func (t *ForumThread) toSyncObject() map[string]any {
	var authorID any
	if t.AuthorID != nil {
		authorID = *t.AuthorID
	}
	return map[string]any{
		"id": t.ID, "slug": t.Slug, "author": t.Author, "authorId": authorID,
		"title": t.Title, "body": t.Body,
		"createdAt": t.CreatedAt, "lastActivityAt": t.LastActivityAt,
		"replyCount": t.ReplyCount, "views": t.Views,
	}
}

func (r *ForumReply) toSyncObject() map[string]any {
	var authorID any
	if r.AuthorID != nil {
		authorID = *r.AuthorID
	}
	return map[string]any{
		"id": r.ID, "threadId": r.ThreadID, "author": r.Author, "authorId": authorID,
		"body": r.Body, "createdAt": r.CreatedAt,
	}
}

// ── Учёт просмотров (forumViewSessions в Node) ──────────────────────
const (
	forumViewMaxThreads = 1000
	forumViewMaxViewers = 5000
)

var (
	forumViewMu       sync.Mutex
	forumViewSessions = map[string]map[string]bool{}
	forumViewOrder    []string
)

// trackForumView — true, если viewer видит тему впервые.
func trackForumView(threadID, viewerKey string) bool {
	forumViewMu.Lock()
	defer forumViewMu.Unlock()
	if len(forumViewSessions) >= forumViewMaxThreads && !hasForumView(threadID) {
		if len(forumViewOrder) > 0 {
			oldest := forumViewOrder[0]
			forumViewOrder = forumViewOrder[1:]
			delete(forumViewSessions, oldest)
		}
	}
	viewers, ok := forumViewSessions[threadID]
	if !ok {
		viewers = map[string]bool{}
		forumViewSessions[threadID] = viewers
		forumViewOrder = append(forumViewOrder, threadID)
	}
	if viewers[viewerKey] {
		return false
	}
	if len(viewers) >= forumViewMaxViewers {
		return false
	}
	viewers[viewerKey] = true
	return true
}

func hasForumView(id string) bool {
	_, ok := forumViewSessions[id]
	return ok
}

// ── Регистрация ─────────────────────────────────────────────────────

func (s *API) registerForum(mux *http.ServeMux) {
	strict := platform.RateLimit(s.Limiter.Strict, "")
	authMw := auth.AuthMiddleware(s.Cfg.JWTSecret)

	mux.HandleFunc("GET /api/forum/threads", s.handleForumThreads)
	mux.HandleFunc("GET /api/forum/threads/{slug}", s.handleForumThread)
	mux.Handle("DELETE /api/forum/threads/{id}", authMw(http.HandlerFunc(s.handleForumThreadDelete)))
	mux.Handle("POST /api/forum/threads/{id}/delete", authMw(http.HandlerFunc(s.handleForumThreadDelete)))
	mux.HandleFunc("GET /api/forum/threads/{slug}/search", s.handleForumSearch)
	mux.Handle("POST /api/forum/threads/{id}/replies", strict(authMw(http.HandlerFunc(s.handleForumReplyCreate))))
	mux.Handle("DELETE /api/forum/replies/{id}", authMw(http.HandlerFunc(s.handleForumReplyDelete)))
	mux.Handle("POST /api/forum/replies/{id}/delete", authMw(http.HandlerFunc(s.handleForumReplyDelete)))
	mux.Handle("POST /api/forum/replies/{id}/react", strict(authMw(http.HandlerFunc(s.handleForumReplyReact))))
	mux.Handle("POST /api/forum/threads", strict(authMw(http.HandlerFunc(s.handleForumThreadCreate))))
}

// ── GET /api/forum/threads ──────────────────────────────────────────

func (s *API) handleForumThreads(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := dbCtx(r)
	defer cancel()
	page := parseIntQuery(r.URL.Query().Get("page"))
	if page < 0 {
		// Отрицательный page давал отрицательный start и панику среза.
		page = 0
	}
	if page > 1_000_000 {
		// Гигантский page переполнял page*limit.
		page = 1_000_000
	}
	limit := parseIntQuery(r.URL.Query().Get("limit"))
	if limit < 1 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	// F-30: пагинация в SQL, вся таблица больше не выгружается в память.
	// Сначала одна страница с запасом (shadow-бан может скрыть часть строк),
	// total — отдельным COUNT по видимым авторам.
	viewer := s.Auth.Verify(r)
	isAdmin := viewer != nil && auth.IsSiteAdminName(ctx, viewer.Username)

	offset := page * limit
	fetch := limit
	if !isAdmin {
		// добираем до limit видимых строк с запасом на скрытых авторов
		fetch = limit + 50
	}

	visible := []ForumThread{}
	for len(visible) < limit && fetch <= 500 {
		rows, err := platform.Query(ctx,
			"SELECT "+forumThreadColumns+" FROM forum_threads ORDER BY last_activity_at DESC LIMIT $1 OFFSET $2", fetch, offset)
		if err != nil {
			logErr("[Forum] threads:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
		var batch []ForumThread
		for rows.Next() {
			t, err := scanForumThread(rows)
			if err != nil {
				continue
			}
			batch = append(batch, t)
		}
		rows.Close()
		if len(batch) == 0 {
			break
		}
		// Темы авторов в теневом бане остальным не показываются.
		kept := moderation.FilterAuthors(ctx, viewer, batch, func(t ForumThread) string { return t.Author }, "all")
		visible = append(visible, kept...)
		if len(batch) < fetch {
			break
		}
		offset += len(batch)
		fetch += 100
	}

	total := 0
	if err := platform.QueryRow(ctx, "SELECT COUNT(*) FROM forum_threads").Scan(&total); err != nil {
		total = len(visible)
	}

	end := limit
	if end > len(visible) {
		end = len(visible)
	}
	out := []map[string]any{}
	for _, t := range visible[:end] {
		out = append(out, forumThreadToJSON(t))
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, map[string]any{
		"threads": out, "total": total, "page": page, "limit": limit,
	})
}

func forumThreadToJSON(t ForumThread) map[string]any {
	m := t.toSyncObject()
	return m
}

func parseIntPage(s string, def int) (int, bool) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return def, false
	}
	return n, true
}

// ── GET /api/forum/threads/:slug — тема + страница ответов ─────────

func (s *API) handleForumThread(w http.ResponseWriter, r *http.Request) {
	slugOrID := r.PathValue("slug")
	ctx, cancel := dbCtx(r)
	defer cancel()

	var t ForumThread
	var authorID sql.NullString
	err := platform.QueryRow(ctx,
		"SELECT "+forumThreadColumns+" FROM forum_threads WHERE slug = $1 OR id = $1", slugOrID).
		Scan(&t.ID, &t.Slug, &t.Author, &authorID, &t.Title, &t.Body, &t.CreatedAt, &t.LastActivityAt, &t.ReplyCount, &t.Views)
	if authorID.Valid {
		v := authorID.String
		t.AuthorID = &v
	}
	if err == sql.ErrNoRows {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Тема не найдена"})
		return
	}
	if err != nil {
		logErr("[Forum] thread:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}

	replyPage := parseIntQuery(r.URL.Query().Get("replyPage"))
	if replyPage < 1 {
		replyPage = 1
	}
	replyLimit := parseIntQuery(r.URL.Query().Get("replyLimit"))
	if replyLimit < 1 {
		replyLimit = 50
	}
	if replyLimit > 100 {
		replyLimit = 100
	}
	start := (replyPage - 1) * replyLimit

	// Ответы авторов в теневом бане скрываются, как в публичном чате.
	allReplies, err := s.forumRepliesOf(ctx, t.ID)
	if err != nil {
		logErr("[Forum] replies:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	allReplies = moderation.FilterAuthors(ctx, s.Auth.Verify(r), allReplies, func(rr ForumReply) string { return rr.Author }, "all")
	totalReplies := len(allReplies)
	end := start + replyLimit
	if start > len(allReplies) {
		start = len(allReplies)
	}
	if end > len(allReplies) {
		end = len(allReplies)
	}
	pageReplies := allReplies[start:end]

	// Реакции ответов ( counts + моя ).
	viewer := s.viewerName(r)
	s.decorateReactions(ctx, pageReplies, viewer)

	// Просмотр темы: уникальный viewer (аккаунт или IP) — +1 раз.
	var viewerKey string
	if claims := s.Auth.Verify(r); claims != nil {
		viewerKey = "u:" + auth.Lower(claims.Username)
	} else {
		viewerKey = "ip:" + platform.GetIP(r)
	}
	if trackForumView(t.ID, viewerKey) {
		t.Views++
		_, _ = platform.Exec(ctx, `UPDATE forum_threads SET views=$2 WHERE id=$1`, t.ID, t.Views)
		s.Bridge.SyncForumThread(t.toSyncObject())
	}

	repliesJSON := []map[string]any{}
	for _, rr := range pageReplies {
		repliesJSON = append(repliesJSON, forumReplyToJSON(rr))
	}
	totalPages := (totalReplies + replyLimit - 1) / replyLimit

	platform.WriteJSONGzip(w, r, http.StatusOK, map[string]any{
		"thread":  forumThreadToJSON(t),
		"replies": repliesJSON,
		"replyMeta": map[string]any{
			"page": replyPage, "limit": replyLimit,
			"total": totalReplies, "totalPages": totalPages,
		},
	})
}

func forumReplyToJSON(rr ForumReply) map[string]any {
	m := rr.toSyncObject()
	reactions := rr.reactionsMap
	if reactions == nil {
		reactions = map[string]int{}
	}
	var myReaction any
	if rr.myReaction != "" {
		myReaction = rr.myReaction
	}
	m["reactions"] = reactions
	m["myReaction"] = myReaction
	return m
}

func (s *API) forumRepliesOf(ctx context.Context, threadID string) ([]ForumReply, error) {
	rows, err := platform.Query(ctx,
		"SELECT "+forumReplyColumns+" FROM forum_replies WHERE thread_id = $1 ORDER BY created_at ASC", threadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ForumReply{}
	for rows.Next() {
		rr, err := scanForumReply(rows)
		if err != nil {
			continue
		}
		out = append(out, rr)
	}
	return out, rows.Err()
}

// ── Удаление темы (DELETE + POST-дублёр) ────────────────────────────

func (s *API) handleForumThreadDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()

	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil {
		platform.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "Не авторизован"})
		return
	}
	var t ForumThread
	var authorID sql.NullString
	err = platform.QueryRow(ctx,
		"SELECT "+forumThreadColumns+" FROM forum_threads WHERE id = $1", id).
		Scan(&t.ID, &t.Slug, &t.Author, &authorID, &t.Title, &t.Body, &t.CreatedAt, &t.LastActivityAt, &t.ReplyCount, &t.Views)
	if err == sql.ErrNoRows {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Не найдено"})
		return
	}
	if err != nil {
		logErr("[Forum] thread delete:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	if user.Role != "admin" && auth.Lower(t.Author) != auth.Lower(user.Username) {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нет прав"})
		return
	}
	if _, err := platform.Exec(ctx, `DELETE FROM forum_threads WHERE id = $1`, t.ID); err != nil {
		logErr("[Forum] thread delete:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	// Ответы темы тоже уходят (в Node forumReplies фильтровали в памяти).
	_, _ = platform.Exec(ctx, `DELETE FROM forum_replies WHERE thread_id = $1`, t.ID)
	s.Bridge.SyncForumThreadDeleted(t.ID)
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ── Поиск по ответам темы ───────────────────────────────────────────

func (s *API) handleForumSearch(w http.ResponseWriter, r *http.Request) {
	slugOrID := r.PathValue("slug")
	ctx, cancel := dbCtx(r)
	defer cancel()

	var threadID string
	err := platform.QueryRow(ctx,
		`SELECT id FROM forum_threads WHERE slug = $1 OR id = $1`, slugOrID).Scan(&threadID)
	if err == sql.ErrNoRows {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Тема не найдена"})
		return
	}
	if err != nil {
		logErr("[Forum] search:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	if q == "" {
		platform.WriteJSON(w, http.StatusOK, map[string]any{"results": []any{}})
		return
	}
	allReplies, err := s.forumRepliesOf(ctx, threadID)
	if err != nil {
		logErr("[Forum] search:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	repliesPerPage := 50
	// Тот же фильтр видимости, что и у страницы темы: поиск выдавал
	// скрытые ответы теневых банов и сбивал номер страницы.
	allReplies = moderation.FilterAuthors(ctx, s.Auth.Verify(r), allReplies, func(rr ForumReply) string { return rr.Author }, "all")
	results := []map[string]any{}
	for idx, reply := range allReplies {
		if strings.Contains(strings.ToLower(reply.Body), q) {
			page := idx/repliesPerPage + 1
			body := reply.Body
			suffix := ""
			if len([]rune(body)) > 200 {
				body = truncateRunes(body, 200)
				suffix = "…"
			}
			results = append(results, map[string]any{
				"id": reply.ID, "author": reply.Author,
				"body": body + suffix, "createdAt": reply.CreatedAt, "page": page,
			})
		}
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"results": results})
}

// ── Создание ответа ─────────────────────────────────────────────────

func (s *API) handleForumReplyCreate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Body string `json:"body"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()

	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil || user.Banned {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Аккаунт заблокирован"})
		return
	}
	var t ForumThread
	var authorID sql.NullString
	err = platform.QueryRow(ctx,
		"SELECT "+forumThreadColumns+" FROM forum_threads WHERE id = $1", id).
		Scan(&t.ID, &t.Slug, &t.Author, &authorID, &t.Title, &t.Body, &t.CreatedAt, &t.LastActivityAt, &t.ReplyCount, &t.Views)
	if err == sql.ErrNoRows {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Тема не найдена"})
		return
	}
	if err != nil {
		logErr("[Forum] reply create:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}

	text := strings.TrimSpace(body.Body)
	if len([]rune(text)) < 2 {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Ответ слишком короткий"})
		return
	}
	if len([]rune(text)) > 5000 {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Ответ слишком длинный (макс. 5 000 символов)"})
		return
	}

	// Не более 10 ответов в сутки (по автору, local midnight).
	dayStart := shared.LocalMidnight(now())
	var todayCount int
	// Ошибка COUNT не игнорируется (fail-open пропускал лимит при сбое БД).
	if cntErr := platform.QueryRow(ctx,
		`SELECT COUNT(*) FROM forum_replies WHERE author = $1 AND created_at >= $2`,
		user.Username, dayStart).Scan(&todayCount); cntErr != nil {
		logErr("[Forum] replies daily limit:", cntErr)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	} else if todayCount >= 10 {
		platform.WriteJSON(w, http.StatusTooManyRequests, map[string]any{"error": "Вы уже написали 10 ответов сегодня. Лимит сбросится в полночь."})
		return
	}

	s.Bridge.AutomodRecord(bridgeEvent(user.Username, "forum", text))
	ts := now().UnixMilli()
	rr := ForumReply{ID: uuid.NewString(), ThreadID: t.ID, Author: user.Username, AuthorID: &user.ID, Body: text, CreatedAt: ts}
	if _, err := platform.Exec(ctx,
		`INSERT INTO forum_replies (id, thread_id, author, author_id, body, created_at)
		 VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (id) DO NOTHING`,
		rr.ID, rr.ThreadID, rr.Author, rr.AuthorID, rr.Body, rr.CreatedAt); err != nil {
		logErr("[Forum] reply insert:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	t.ReplyCount++
	t.LastActivityAt = ts
	_, _ = platform.Exec(ctx,
		`UPDATE forum_threads SET last_activity_at=$2, reply_count=$3 WHERE id=$1`, t.ID, t.LastActivityAt, t.ReplyCount)
	s.Bridge.SyncForumThread(t.toSyncObject())
	s.Bridge.SyncForumReply(rr.toSyncObject())
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "reply": forumReplyToJSON(rr)})
}

// ── Удаление ответа ─────────────────────────────────────────────────

func (s *API) handleForumReplyDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()

	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil {
		platform.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "Не авторизован"})
		return
	}
	var rr ForumReply
	var authorID sql.NullString
	err = platform.QueryRow(ctx,
		"SELECT "+forumReplyColumns+" FROM forum_replies WHERE id = $1", id).
		Scan(&rr.ID, &rr.ThreadID, &rr.Author, &authorID, &rr.Body, &rr.CreatedAt)
	if err == sql.ErrNoRows {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Не найдено"})
		return
	}
	if err != nil {
		logErr("[Forum] reply delete:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	if user.Role != "admin" && auth.Lower(rr.Author) != auth.Lower(user.Username) {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нет прав"})
		return
	}
	var t ForumThread
	var tAuthorID sql.NullString
	err = platform.QueryRow(ctx,
		"SELECT "+forumThreadColumns+" FROM forum_threads WHERE id = $1", rr.ThreadID).
		Scan(&t.ID, &t.Slug, &t.Author, &tAuthorID, &t.Title, &t.Body, &t.CreatedAt, &t.LastActivityAt, &t.ReplyCount, &t.Views)
	if err == nil {
		t.ReplyCount--
		if t.ReplyCount < 0 {
			t.ReplyCount = 0
		}
		_, _ = platform.Exec(ctx, `UPDATE forum_threads SET reply_count=$2 WHERE id=$1`, t.ID, t.ReplyCount)
		s.Bridge.SyncForumThread(t.toSyncObject())
	}
	if _, err := platform.Exec(ctx, `DELETE FROM forum_replies WHERE id = $1`, rr.ID); err != nil {
		logErr("[Forum] reply delete:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	s.Bridge.SyncForumReplyDeleted(rr.ID)
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ── Реакции на ответы ───────────────────────────────────────────────

var forumReplyEmojis = []string{"👍", "👎", "❤️", "😂", "😮", "♟️"}

func (s *API) handleForumReplyReact(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Emoji string `json:"emoji"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()

	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil || user.Banned {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нет доступа"})
		return
	}
	var existsID string
	err = platform.QueryRow(ctx, `SELECT id FROM forum_replies WHERE id=$1`, id).Scan(&existsID)
	if err == sql.ErrNoRows {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Ответ не найден"})
		return
	}
	if err != nil {
		logErr("[Forum] react:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}

	allowed := false
	for _, e := range forumReplyEmojis {
		if e == body.Emoji {
			allowed = true
		}
	}
	if !allowed {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Неверный эмоджи"})
		return
	}
	usernameLow := auth.Lower(user.Username)

	var existingEmoji string
	err = platform.QueryRow(ctx,
		`SELECT emoji FROM forum_reply_reactions WHERE reply_id=$1 AND username_low=$2`, id, usernameLow).Scan(&existingEmoji)
	switch {
	case err == nil && existingEmoji == body.Emoji:
		_, _ = platform.Exec(ctx, `DELETE FROM forum_reply_reactions WHERE reply_id=$1 AND username_low=$2`, id, usernameLow)
	case err == nil:
		_, _ = platform.Exec(ctx, `UPDATE forum_reply_reactions SET emoji=$1 WHERE reply_id=$2 AND username_low=$3`, body.Emoji, id, usernameLow)
	default:
		_, _ = platform.Exec(ctx,
			`INSERT INTO forum_reply_reactions (reply_id, username_low, emoji, created_at) VALUES ($1,$2,$3,$4)`,
			id, usernameLow, body.Emoji, now().UnixMilli())
	}

	// wasRemoved фиксируем сразу: переменная err ниже перезаписывается
	// запросом реакций и «моя реакция» ломалась.
	wasRemoved := existingEmoji == body.Emoji
	reactions := map[string]int{}
	rows, qerr := platform.Query(ctx, `SELECT emoji, COUNT(*) AS cnt FROM forum_reply_reactions WHERE reply_id=$1 GROUP BY emoji`, id)
	if qerr == nil {
		for rows.Next() {
			var e string
			var cnt int
			if rows.Scan(&e, &cnt) == nil {
				reactions[e] = cnt
			}
		}
		rows.Close()
	}
	mineNow := body.Emoji
	if wasRemoved {
		mineNow = ""
	}
	var myReaction any
	if mineNow != "" {
		myReaction = mineNow
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "reactions": reactions, "myReaction": myReaction})
}

// ── Создание темы ───────────────────────────────────────────────────

func (s *API) handleForumThreadCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()

	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil || user.Banned {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Аккаунт заблокирован"})
		return
	}

	title := body.Title
	text := body.Body
	if strings.TrimSpace(title) == "" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Укажите заголовок"})
		return
	}
	if strings.TrimSpace(text) == "" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Укажите текст"})
		return
	}
	if len([]rune(title)) > 120 {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Заголовок слишком длинный (макс 120)"})
		return
	}
	if len([]rune(text)) > 10000 {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Текст слишком длинный (макс 10 000)"})
		return
	}

	// Не более 3 тем в сутки на пользователя.
	dayStart := shared.LocalMidnight(now())
	var todayCount int
	if cntErr := platform.QueryRow(ctx,
		`SELECT COUNT(*) FROM forum_threads WHERE author = $1 AND created_at >= $2`,
		user.Username, dayStart).Scan(&todayCount); cntErr != nil {
		logErr("[Forum] threads daily limit:", cntErr)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	} else if todayCount >= 3 {
		platform.WriteJSON(w, http.StatusTooManyRequests, map[string]any{"error": "Вы уже создали 3 темы сегодня. Лимит сбросится в полночь."})
		return
	}

	id := uuid.NewString()
	slug := shared.MakeSlug(title, id)
	ts := now().UnixMilli()
	t := ForumThread{
		ID: id, Slug: slug, Author: user.Username, AuthorID: &user.ID,
		Title: strings.TrimSpace(title), Body: strings.TrimSpace(text),
		CreatedAt: ts, LastActivityAt: ts, ReplyCount: 0, Views: 0,
	}

	s.Bridge.AutomodRecord(bridgeEvent(user.Username, "forum", strings.TrimSpace(title)+"\n"+strings.TrimSpace(text)))
	if _, err := platform.Exec(ctx, `
		INSERT INTO forum_threads (id, slug, author, author_id, title, body, created_at, last_activity_at, reply_count, views)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		ON CONFLICT (id) DO UPDATE SET last_activity_at=$8, reply_count=$9, views=$10`,
		t.ID, t.Slug, t.Author, t.AuthorID, t.Title, t.Body, t.CreatedAt, t.LastActivityAt, t.ReplyCount, t.Views); err != nil {
		logErr("[Forum] thread insert:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	s.Bridge.SyncForumThread(t.toSyncObject())
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "thread": map[string]any{"id": t.ID, "slug": t.Slug, "title": t.Title}})
}

// ── decorateReactions — counts + myReaction для страницы ответов ────

func (s *API) decorateReactions(ctx context.Context, replies []ForumReply, viewer string) {
	if len(replies) == 0 {
		return
	}
	ids := make([]string, 0, len(replies))
	for _, rr := range replies {
		ids = append(ids, rr.ID)
	}
	args := []any{}
	ph := ""
	for i, id := range ids {
		if i > 0 {
			ph += ","
		}
		ph += "$" + strconv.Itoa(i+1)
		args = append(args, id)
	}
	counts := map[string]map[string]int{}
	mine := map[string]string{}
	q := `SELECT reply_id, emoji, COUNT(*) AS cnt FROM forum_reply_reactions WHERE reply_id IN (` + ph + `) GROUP BY reply_id, emoji`
	if rows, err := platform.Query(ctx, q, args...); err == nil {
		for rows.Next() {
			var rid, emoji string
			var cnt int
			if rows.Scan(&rid, &emoji, &cnt) == nil {
				if counts[rid] == nil {
					counts[rid] = map[string]int{}
				}
				counts[rid][emoji] = cnt
			}
		}
		rows.Close()
	}
	if viewer != "" {
		// Аналогично blog-комментариям: массив вместо списка плейсхолдеров,
		// иначе $1 коллизирует с пользователем и myReaction всегда null.
		q2 := `SELECT reply_id, emoji FROM forum_reply_reactions WHERE username_low = $1 AND reply_id = ANY($2::text[])`
		args2 := []any{viewer, ids}
		if rows, err := platform.Query(ctx, q2, args2...); err == nil {
			for rows.Next() {
				var rid, emoji string
				if rows.Scan(&rid, &emoji) == nil {
					mine[rid] = emoji
				}
			}
			rows.Close()
		}
	}
	for i := range replies {
		replies[i].reactionsMap = counts[replies[i].ID]
		replies[i].myReaction = mine[replies[i].ID]
	}
}

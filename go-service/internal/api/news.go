// news.go — порт server/routes/news.js (17 API-эндпоинтов, включая /api/upload).
// Новости пишут только авторы, назначенные владельцем (username 'chesshome').
// HTML-страницы остаются в Node. Мультипарт /api/upload: 5 МБ, проверка
// mimetype + magic bytes, запись в public/uploads (отдаёт nginx).
package api

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"chesshome-go/internal/auth"
	"chesshome-go/internal/moderation"
	"chesshome-go/internal/platform"
	"chesshome-go/internal/shared"
)

const newsOwnerUsername = "chesshome"

func (s *API) isNewsOwner(username string) bool {
	return username != "" && auth.Lower(username) == newsOwnerUsername
}

// isNewsAuthorUser — владелец ИЛИ есть в news_authors (без учёта регистра).
func (s *API) isNewsAuthorUser(ctx context.Context, username string) bool {
	if s.isNewsOwner(username) {
		return true
	}
	low := auth.Lower(username)
	var one string
	err := platform.QueryRow(ctx,
		`SELECT username_low FROM news_authors WHERE username_low = $1`, low).Scan(&one)
	return err == nil
}

// ── Модель ──────────────────────────────────────────────────────────

type NewsPost struct {
	ID        string
	Title     string
	Body      string
	Author    string
	Status    string
	Views     int
	Likes     int
	Dislikes  int
	Cover     string
	CreatedAt int64
	UpdatedAt *int64
}

const newsColumns = `id, title, LEFT(body, 400) AS body, author, status, views, likes, dislikes, cover, created_at, updated_at`

func scanNewsPost(rows *sql.Rows) (NewsPost, error) {
	var p NewsPost
	var updatedAt sql.NullInt64
	err := rows.Scan(&p.ID, &p.Title, &p.Body, &p.Author, &p.Status, &p.Views, &p.Likes, &p.Dislikes, &p.Cover, &p.CreatedAt, &updatedAt)
	if err != nil {
		return p, err
	}
	if updatedAt.Valid {
		v := updatedAt.Int64
		p.UpdatedAt = &v
	}
	return p, nil
}

func (p *NewsPost) toSyncObject() map[string]any {
	var updatedAt any
	if p.UpdatedAt != nil {
		updatedAt = *p.UpdatedAt
	}
	return map[string]any{
		"id": p.ID, "title": p.Title, "body": p.Body, "author": p.Author,
		"status": p.Status, "views": p.Views, "likes": p.Likes, "dislikes": p.Dislikes,
		"cover": p.Cover, "createdAt": p.CreatedAt, "updatedAt": updatedAt,
	}
}

// newsSanitize — точный порт newsSanitize.
func newsSanitize(p NewsPost, withBody bool) map[string]any {
	var updatedAt any
	if p.UpdatedAt != nil {
		updatedAt = *p.UpdatedAt
	}
	o := map[string]any{
		"id": p.ID, "title": p.Title, "author": p.Author, "status": p.Status,
		"cover": p.Cover, "views": p.Views, "likes": p.Likes, "dislikes": p.Dislikes,
		"createdAt": p.CreatedAt, "updatedAt": updatedAt,
	}
	if withBody {
		o["body"] = p.Body
	}
	return o
}

func (s *API) loadNewsPosts(ctx context.Context) ([]NewsPost, error) {
	rows, err := platform.Query(ctx, "SELECT "+newsColumns+" FROM news_posts ORDER BY created_at DESC")
	if err != nil {
		logErr("[News] load:", err)
		return nil, err
	}
	defer rows.Close()
	posts := []NewsPost{}
	for rows.Next() {
		p, err := scanNewsPost(rows)
		if err != nil {
			continue
		}
		posts = append(posts, p)
	}
	return posts, nil
}

func (s *API) newsPostByID(ctx context.Context, id string, p *NewsPost) bool {
	row := platform.QueryRow(ctx, "SELECT "+newsColumns+" FROM news_posts WHERE id = $1", id)
	var updatedAt sql.NullInt64
	err := row.Scan(&p.ID, &p.Title, &p.Body, &p.Author, &p.Status, &p.Views, &p.Likes, &p.Dislikes, &p.Cover, &p.CreatedAt, &updatedAt)
	if err != nil {
		return false
	}
	if updatedAt.Valid {
		v := updatedAt.Int64
		p.UpdatedAt = &v
	}
	return true
}

// newsSave — сохранение правок ТОЛЬКО редактируемых полей (см. blogSave):
// полный upsert затирал параллельные просмотры/лайки/дизлайки.
func (s *API) newsSave(ctx context.Context, p *NewsPost) error {
	var updatedAt any
	if p.UpdatedAt != nil {
		updatedAt = *p.UpdatedAt
	}
	_, err := platform.Exec(ctx, `
		UPDATE news_posts
		SET title=$2, body=$3, status=$4, cover=$5, updated_at=$6
		WHERE id=$1`,
		p.ID, p.Title, p.Body, p.Status, p.Cover, updatedAt)
	return err
}

// ── Регистрация ─────────────────────────────────────────────────────

func (s *API) registerNews(mux *http.ServeMux) {
	strict := platform.RateLimit(s.Limiter.Strict, "")
	// Полный AuthMiddleware вместо TokenOnly (см. комментарий в blog.go).
	authMw := auth.AuthMiddleware(s.Cfg.JWTSecret)

	mux.HandleFunc("GET /api/news", s.handleNewsList)
	mux.HandleFunc("GET /api/news/{id}", s.handleNewsGet)
	mux.Handle("POST /api/news", strict(authMw(http.HandlerFunc(s.handleNewsCreate))))
	mux.Handle("PATCH /api/news/{id}", strict(authMw(http.HandlerFunc(s.handleNewsPatch))))
	mux.Handle("DELETE /api/news/{id}", authMw(http.HandlerFunc(s.handleNewsDelete)))
	mux.Handle("POST /api/news/{id}/delete", authMw(http.HandlerFunc(s.handleNewsDelete)))
	mux.Handle("POST /api/news/{id}/like", strict(authMw(http.HandlerFunc(s.handleNewsLike))))
	mux.Handle("POST /api/news/{id}/dislike", strict(authMw(http.HandlerFunc(s.handleNewsDislike))))
	mux.HandleFunc("GET /api/news/authors", s.handleNewsAuthors)
	mux.Handle("POST /api/news/authors", authMw(http.HandlerFunc(s.handleNewsAuthorsAdd)))
	mux.Handle("POST /api/news/authors/remove", authMw(http.HandlerFunc(s.handleNewsAuthorsRemove)))
	mux.HandleFunc("GET /api/news/{id}/comments", s.handleNewsComments)
	mux.Handle("POST /api/news/{id}/comments", strict(authMw(http.HandlerFunc(s.handleNewsCommentCreate))))
	mux.Handle("DELETE /api/news/{id}/comments/{cid}", authMw(http.HandlerFunc(s.handleNewsCommentDelete)))
	mux.Handle("POST /api/news/{id}/comments/{cid}/delete", authMw(http.HandlerFunc(s.handleNewsCommentDelete)))
	mux.Handle("POST /api/news/{id}/comments/mod", authMw(http.HandlerFunc(s.handleNewsCommentMod)))
	mux.Handle("POST /api/upload", strict(authMw(http.HandlerFunc(s.handleUpload))))
}

// ── GET /api/news — список ──────────────────────────────────────────

func (s *API) handleNewsList(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := dbCtx(r)
	defer cancel()
	q := r.URL.Query()
	page := parseIntQuery(q.Get("page"))
	if page < 0 {
		page = 0
	}
	limit := parseIntQuery(q.Get("limit"))
	if limit < 1 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	status := q.Get("status")

	caller := s.viewerName(r)
	isOwner := s.isNewsOwner(caller)

	posts, nlerr := s.loadNewsPosts(ctx)
	if nlerr != nil {
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	list := filterSlice(posts, func(p NewsPost) bool {
		if p.Status == "hidden" {
			// Скрытые видит только владелец и только на вкладке «Скрытые».
			return status == "hidden" && isOwner
		}
		if status == "hidden" {
			return false
		}
		if p.Status != "published" {
			if caller == "" {
				return false
			}
			if !isOwner && auth.Lower(p.Author) != caller {
				return false
			}
			return status == "drafts"
		}
		return status != "drafts"
	})

	if status == "drafts" || status == "hidden" {
		sortNewsByUpdated(list)
	} else {
		sortNewsByCreated(list)
	}

	// Публичный список не показывает статьи авторов в теневом бане.
	if status != "drafts" && status != "hidden" {
		list = moderation.FilterAuthors(ctx, s.Auth.Verify(r), list, func(p NewsPost) string { return p.Author }, "all")
	}

	start := page * limit
	end := start + limit
	if start > len(list) {
		start = len(list)
	}
	if end > len(list) {
		end = len(list)
	}
	out := []map[string]any{}
	for _, p := range list[start:end] {
		out = append(out, newsSanitize(p, false))
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, map[string]any{"posts": out, "total": len(list)})
}

func sortNewsByUpdated(list []NewsPost) {
	sortSliceStable(list, func(i, j int) bool { return newsUpdOrCr(list[i]) > newsUpdOrCr(list[j]) })
}

func sortNewsByCreated(list []NewsPost) {
	sortSliceStable(list, func(i, j int) bool { return list[i].CreatedAt > list[j].CreatedAt })
}

func newsUpdOrCr(p NewsPost) int64 {
	if p.UpdatedAt != nil {
		return *p.UpdatedAt
	}
	return p.CreatedAt
}

// ── GET /api/news/:id ───────────────────────────────────────────────

func (s *API) handleNewsGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := dbCtx(r)
	defer cancel()
	var p NewsPost
	if !s.newsPostByID(ctx, id, &p) {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Новость не найдена"})
		return
	}
	if p.Status == "hidden" {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Новость не найдена"})
		return
	}
	caller := s.viewerName(r)
	if p.Status != "published" {
		canSee := caller != "" && (s.isNewsOwner(caller) || auth.Lower(p.Author) == caller)
		if !canSee {
			platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Черновик"})
			return
		}
	}

	if r.URL.Query().Get("noview") != "1" && p.Status == "published" {
		viewerKey := ""
		if caller != "" {
			viewerKey = "u:" + caller
		} else if did := auth.EnsureDeviceID(w, r, s.Cfg.JWTSecret); did != "" {
			viewerKey = "d:" + did
		} else {
			// F-101: стабильный ключ гостя без cookies (HMAC IP+UA).
			viewerKey = auth.GuestViewKey(r, s.Cfg.JWTSecret)
		}
		if viewerKey != "" {
			res, err := platform.Exec(ctx,
				`INSERT INTO news_views (viewer_key,post_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, viewerKey, p.ID)
			if err == nil {
				if n, _ := res.RowsAffected(); n == 1 {
					_, _ = platform.Exec(ctx, `UPDATE news_posts SET views = views + 1 WHERE id = $1`, p.ID)
					p.Views++
				}
			} else {
				logErr("[News] view:", err)
			}
		}
	}

	liked, disliked := false, false
	if caller != "" {
		if u, err := auth.GetUser(ctx, caller); err == nil && u != nil {
			var one string
			if platform.QueryRow(ctx, `SELECT 1 FROM news_likes WHERE user_id=$1 AND post_id=$2`, u.ID, p.ID).Scan(&one) == nil {
				liked = true
			}
			if platform.QueryRow(ctx, `SELECT 1 FROM news_dislikes WHERE user_id=$1 AND post_id=$2`, u.ID, p.ID).Scan(&one) == nil {
				disliked = true
			}
		}
	}

	// F-36: статьи забаненных/скрытых авторов не отдаются (паритет с блогом).
	if !moderation.IsAuthorVisible(ctx, s.Auth.Verify(r), p.Author, "all") {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Новость не найдена"})
		return
	}

	data := newsSanitize(p, true)
	data["liked"] = liked
	data["disliked"] = disliked
	platform.WriteJSONGzip(w, r, http.StatusOK, data)
}

// ── POST /api/news — создание (только авторы новостей) ──────────────

func (s *API) handleNewsCreate(w http.ResponseWriter, r *http.Request) {
	var body newsBody
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()

	if !s.isNewsAuthorUser(ctx, claims.Username) {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Только авторы новостей могут писать статьи"})
		return
	}
	title := shared.DecodeBlogField(derefStr(body.Title), body.Encoding)
	text := shared.DecodeBlogField(derefStr(body.Body), body.Encoding)
	if strings.TrimSpace(title) == "" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Укажите заголовок"})
		return
	}
	if strings.TrimSpace(text) == "" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Укажите текст"})
		return
	}
	if len([]rune(title)) > 200 {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Заголовок слишком длинный (макс 200)"})
		return
	}
	if len([]rune(text)) > blogBodyMax {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Текст слишком длинный (макс 100 000 символов)"})
		return
	}
	// cover: undefined/null → ''; строка длиннее 500 → 'Некорректная обложка'.
	cover := ""
	if body.Cover != nil {
		c, ok := body.Cover.(string)
		if !ok || len([]rune(c)) > 500 {
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Некорректная обложка"})
			return
		}
		cover = c
	}

	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Пользователь не найден"})
		return
	}
	if user.Banned {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Заблокированные пользователи не могут создавать новости"})
		return
	}

	status := "draft"
	if body.Status != nil && (*body.Status == "published" || *body.Status == "draft") {
		status = *body.Status
	}
	p := NewsPost{
		ID: uuid.NewString(), Title: strings.TrimSpace(title), Body: strings.TrimSpace(text),
		Author: user.Username, Status: status, Cover: cover, CreatedAt: now().UnixMilli(),
	}
	if _, err := platform.Exec(ctx, `
		INSERT INTO news_posts (id, title, body, author, status, views, likes, dislikes, cover, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,0,0,0,$6,$7,NULL)`,
		p.ID, p.Title, p.Body, p.Author, p.Status, p.Cover, p.CreatedAt); err != nil {
		logErr("[News] create:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	s.Bridge.SyncNewsPost(p.toSyncObject())
	platform.WriteJSON(w, http.StatusOK, newsSanitize(p, true))
}

type newsBody struct {
	Title    *string `json:"title"`
	Body     *string `json:"body"`
	Cover    any     `json:"cover"`
	Status   *string `json:"status"`
	Encoding string  `json:"encoding"`
}

// ── PATCH /api/news/:id ─────────────────────────────────────────────

func (s *API) handleNewsPatch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body newsBody
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	claims := auth.UserFromCtx(r)
	caller := claims.Username
	ctx, cancel := dbCtx(r)
	defer cancel()

	var p NewsPost
	if !s.newsPostByID(ctx, id, &p) {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Новость не найдена"})
		return
	}
	if !s.isNewsOwner(caller) && auth.Lower(p.Author) != auth.Lower(caller) {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нет доступа"})
		return
	}

	title := shared.DecodeBlogField(derefStr(body.Title), body.Encoding)
	text := shared.DecodeBlogField(derefStr(body.Body), body.Encoding)
	if body.Title != nil {
		if strings.TrimSpace(title) == "" {
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Заголовок не может быть пустым"})
			return
		}
		p.Title = truncateRunes(strings.TrimSpace(title), 200)
	}
	if body.Body != nil {
		if strings.TrimSpace(text) == "" {
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Текст не может быть пустым"})
			return
		}
		p.Body = truncateRunes(strings.TrimSpace(text), blogBodyMax)
	}
	if body.Cover != nil {
		// cover: строка → срез до 500; не строка (null/число) → ''.
		if c, ok := body.Cover.(string); ok {
			p.Cover = truncateRunes(c, 500)
		} else {
			p.Cover = ""
		}
	}
	if body.Status != nil && (*body.Status == "published" || *body.Status == "draft" || *body.Status == "hidden") {
		// Прикрывать/возвращать может только владелец.
		if (*body.Status == "hidden" || p.Status == "hidden") && !s.isNewsOwner(caller) {
			platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Скрывать и восстанавливать новости может только владелец"})
			return
		}
		p.Status = *body.Status
	}
	p.UpdatedAt = ptrInt64(now().UnixMilli())
	if err := s.newsSave(ctx, &p); err != nil {
		logErr("[News] patch:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	s.Bridge.SyncNewsPost(p.toSyncObject())
	platform.WriteJSON(w, http.StatusOK, newsSanitize(p, true))
}

// ── DELETE /api/news/:id (+ POST-дублёр) ────────────────────────────

func (s *API) handleNewsDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	claims := auth.UserFromCtx(r)
	caller := claims.Username
	ctx, cancel := dbCtx(r)
	defer cancel()

	var p NewsPost
	if !s.newsPostByID(ctx, id, &p) {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Новость не найдена"})
		return
	}
	if !s.isNewsOwner(caller) && auth.Lower(p.Author) != auth.Lower(caller) {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нет доступа"})
		return
	}
	if _, err := platform.Exec(ctx, `DELETE FROM news_posts WHERE id=$1`, p.ID); err != nil {
		logErr("[News] delete:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	_, _ = platform.Exec(ctx, `DELETE FROM news_likes WHERE post_id=$1`, p.ID)
	_, _ = platform.Exec(ctx, `DELETE FROM news_dislikes WHERE post_id=$1`, p.ID)
	_, _ = platform.Exec(ctx, `DELETE FROM news_views WHERE post_id=$1`, p.ID)
	_, _ = platform.Exec(ctx, `DELETE FROM news_comments WHERE post_id=$1`, p.ID)
	_, _ = platform.Exec(ctx, `DELETE FROM news_comment_mutes WHERE post_id=$1`, p.ID)
	s.Bridge.SyncNewsPostDeleted(p.ID)
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ── Лайк/дизлайк (взаимоисключающие) ────────────────────────────────

func (s *API) handleNewsLike(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Unlike bool `json:"unlike"`
	}
	_ = platform.DecodeBody(w, r, &body)
	ctx, cancel := dbCtx(r)
	defer cancel()

	var p NewsPost
	if !s.newsPostByID(ctx, id, &p) {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Новость не найдена"})
		return
	}
	if p.Status != "published" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Нельзя оценить черновик"})
		return
	}
	claims := auth.UserFromCtx(r)
	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Пользователь не найден"})
		return
	}
	if user.Banned {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Заблокированные не могут ставить оценки"})
		return
	}

	// Атомарные инкременты (SET likes = likes + 1) вместо read-modify-write
	// по прочитанной строке: параллельные лайки терялись, а повторный лайк
	// ловил нарушение уникальности (ошибка игнорировалась, счётчик дрейфовал).
	if body.Unlike {
		if res, err := platform.Exec(ctx, `DELETE FROM news_likes WHERE user_id=$1 AND post_id=$2`, user.ID, p.ID); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				_ = platform.QueryRow(ctx, `UPDATE news_posts SET likes = GREATEST(likes - 1, 0) WHERE id=$1 RETURNING likes`, p.ID).Scan(&p.Likes)
			}
		}
	} else {
		if res, err := platform.Exec(ctx, `INSERT INTO news_likes (user_id,post_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, user.ID, p.ID); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				if res2, err2 := platform.Exec(ctx, `DELETE FROM news_dislikes WHERE user_id=$1 AND post_id=$2`, user.ID, p.ID); err2 == nil {
					if n2, _ := res2.RowsAffected(); n2 > 0 {
						_ = platform.QueryRow(ctx, `UPDATE news_posts SET dislikes = GREATEST(dislikes - 1, 0) WHERE id=$1 RETURNING dislikes`, p.ID).Scan(&p.Dislikes)
					}
				}
				_ = platform.QueryRow(ctx, `UPDATE news_posts SET likes = likes + 1 WHERE id=$1 RETURNING likes`, p.ID).Scan(&p.Likes)
			}
		}
	}
	s.Bridge.SyncNewsPost(p.toSyncObject())
	platform.WriteJSON(w, http.StatusOK, map[string]any{"likes": p.Likes, "dislikes": p.Dislikes, "liked": !body.Unlike, "disliked": false})
}

func (s *API) handleNewsDislike(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Undislike bool `json:"undislike"`
	}
	_ = platform.DecodeBody(w, r, &body)
	ctx, cancel := dbCtx(r)
	defer cancel()

	var p NewsPost
	if !s.newsPostByID(ctx, id, &p) {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Новость не найдена"})
		return
	}
	if p.Status != "published" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Нельзя оценить черновик"})
		return
	}
	claims := auth.UserFromCtx(r)
	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Пользователь не найден"})
		return
	}
	if user.Banned {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Заблокированные не могут ставить оценки"})
		return
	}

	// Атомарные инкременты — см. комментарий в handleNewsLike.
	if body.Undislike {
		if res, err := platform.Exec(ctx, `DELETE FROM news_dislikes WHERE user_id=$1 AND post_id=$2`, user.ID, p.ID); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				_ = platform.QueryRow(ctx, `UPDATE news_posts SET dislikes = GREATEST(dislikes - 1, 0) WHERE id=$1 RETURNING dislikes`, p.ID).Scan(&p.Dislikes)
			}
		}
	} else {
		if res, err := platform.Exec(ctx, `INSERT INTO news_dislikes (user_id,post_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, user.ID, p.ID); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				if res2, err2 := platform.Exec(ctx, `DELETE FROM news_likes WHERE user_id=$1 AND post_id=$2`, user.ID, p.ID); err2 == nil {
					if n2, _ := res2.RowsAffected(); n2 > 0 {
						_ = platform.QueryRow(ctx, `UPDATE news_posts SET likes = GREATEST(likes - 1, 0) WHERE id=$1 RETURNING likes`, p.ID).Scan(&p.Likes)
					}
				}
				_ = platform.QueryRow(ctx, `UPDATE news_posts SET dislikes = dislikes + 1 WHERE id=$1 RETURNING dislikes`, p.ID).Scan(&p.Dislikes)
			}
		}
	}
	s.Bridge.SyncNewsPost(p.toSyncObject())
	platform.WriteJSON(w, http.StatusOK, map[string]any{"likes": p.Likes, "dislikes": p.Dislikes, "liked": false, "disliked": !body.Undislike})
}

func clampDown(v int) int {
	if v < 0 {
		return 0
	}
	return v
}

// ── Авторы новостей ─────────────────────────────────────────────────

func (s *API) handleNewsAuthors(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := dbCtx(r)
	defer cancel()
	rows, err := platform.Query(ctx, `SELECT username FROM news_authors ORDER BY created_at ASC`)
	if err != nil {
		logErr("[News] authors:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	defer rows.Close()
	authors := []string{}
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			authors = append(authors, name)
		}
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"owner": newsOwnerUsername, "authors": authors})
}

func (s *API) handleNewsAuthorsAdd(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()

	if !s.isNewsOwner(claims.Username) {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Только владелец может назначать авторов"})
		return
	}
	if strings.TrimSpace(body.Username) == "" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Укажите никнейм"})
		return
	}
	target, err := auth.GetUser(ctx, auth.Lower(strings.TrimSpace(body.Username)))
	if err != nil || target == nil {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Пользователь не найден"})
		return
	}
	if s.isNewsOwner(target.Username) {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Владелец и так может публиковать новости"})
		return
	}
	var one string
	if platform.QueryRow(ctx, `SELECT username_low FROM news_authors WHERE username_low=$1`, auth.Lower(target.Username)).Scan(&one) == nil {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Этот пользователь уже автор новостей"})
		return
	}
	if _, err := platform.Exec(ctx,
		`INSERT INTO news_authors (username,username_low,created_at) VALUES ($1,$2,$3) ON CONFLICT (username_low) DO NOTHING`,
		target.Username, auth.Lower(target.Username), now().UnixMilli()); err != nil {
		logErr("[News] author add:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	// Ответ — полный список, как newsAuthors.push(...) в Node.
	rows, err := platform.Query(ctx, `SELECT username FROM news_authors ORDER BY created_at ASC`)
	if err != nil {
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	defer rows.Close()
	authors := []string{}
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			authors = append(authors, name)
		}
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "authors": authors})
}

func (s *API) handleNewsAuthorsRemove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()

	if !s.isNewsOwner(claims.Username) {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Только владелец может снимать авторов"})
		return
	}
	if strings.TrimSpace(body.Username) == "" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Укажите никнейм"})
		return
	}
	low := auth.Lower(strings.TrimSpace(body.Username))
	if _, err := platform.Exec(ctx, `DELETE FROM news_authors WHERE username_low=$1`, low); err != nil {
		logErr("[News] author remove:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	rows, err := platform.Query(ctx, `SELECT username FROM news_authors ORDER BY created_at ASC`)
	if err != nil {
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	defer rows.Close()
	authors := []string{}
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			authors = append(authors, name)
		}
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "authors": authors})
}

// blog.go — порт server/routes/blog.js (14 API-эндпоинтов + сохранение HTML-
// страницы /blog/:id/comments в Node.js).
//
// В Node список статей держали в памяти (blogPosts), синхронизированном с БД
// отложенными сохранениями. В Go источник истины — БД: выборка читает строки
// напрямую (датасет невелик), а просмотры/лайки пишутся сразу. Чтобы
// BotModerator и автомодерация в Node видели контент как раньше, каждая
// запись зеркалируется в кэш Node через internal-мост (sync/blog-post).
package api

import (
	"context"
	"database/sql"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"

	"chesshome-go/internal/auth"
	"chesshome-go/internal/moderation"
	"chesshome-go/internal/platform"
	"chesshome-go/internal/shared"
)

const (
	blogTitleMax   = 200
	blogBodyMax    = 100000
	blogCommentMax = 4000
)

var blogReactEmojis = []string{"👍", "❤️", "😂", "😮", "😢", "😡", "♟️", "👎"}

// ── Модель ──────────────────────────────────────────────────────────

type BlogPost struct {
	ID        string
	Title     string
	Body      string
	Author    string
	Status    string
	Views     int
	Likes     int
	LikedBy   []string
	Community bool
	CreatedAt int64
	UpdatedAt *int64
}

const blogColumns = `id, title, body, author, status, views, likes, liked_by, created_at, updated_at, community`

func scanBlogPost(rows *sql.Rows) (BlogPost, error) {
	var p BlogPost
	var likedBy []byte
	var updatedAt sql.NullInt64
	var status string
	err := rows.Scan(&p.ID, &p.Title, &p.Body, &p.Author, &status, &p.Views, &p.Likes, &likedBy, &p.CreatedAt, &updatedAt, &p.Community)
	if err != nil {
		return p, err
	}
	p.Status = status
	if updatedAt.Valid {
		v := updatedAt.Int64
		p.UpdatedAt = &v
	}
	if len(likedBy) > 0 {
		_ = jsonUnmarshal(likedBy, &p.LikedBy)
	}
	return p, nil
}

func (p *BlogPost) toSyncObject() map[string]any {
	likedBy := p.LikedBy
	if likedBy == nil {
		likedBy = []string{}
	}
	var updatedAt any
	if p.UpdatedAt != nil {
		updatedAt = *p.UpdatedAt
	}
	return map[string]any{
		"id": p.ID, "title": p.Title, "body": p.Body, "author": p.Author,
		"status": p.Status, "views": p.Views, "likes": p.Likes,
		"likedBy": likedBy, "community": p.Community,
		"createdAt": p.CreatedAt, "updatedAt": updatedAt,
	}
}

// blogSanitize — точный порт blogSanitize (withoutBody=false для списков).
func blogSanitize(p BlogPost, withBody bool) map[string]any {
	var updatedAt any
	if p.UpdatedAt != nil {
		updatedAt = *p.UpdatedAt
	}
	o := map[string]any{
		"id": p.ID, "title": p.Title, "author": p.Author, "status": p.Status,
		"views": p.Views, "likes": p.Likes,
		"community": p.Community,
		"createdAt": p.CreatedAt, "updatedAt": updatedAt,
	}
	if withBody {
		o["body"] = p.Body
	}
	return o
}

// ── Загрузка всех постов (в Node это была память blogPosts) ─────────

// F-30: списки больше не тянут всю таблицу с body — только превью,
// фильтры/сортировка/пагинация в SQL.
const blogListColumns = `id, title, LEFT(body, 400) AS body, author, status, views, likes, liked_by, created_at, updated_at, community`

func (s *API) loadBlogPosts(ctx context.Context) ([]BlogPost, error) {
	rows, err := platform.Query(ctx, "SELECT "+blogListColumns+" FROM blog_posts ORDER BY created_at DESC")
	if err != nil {
		logErr("[Blog] load:", err)
		return nil, err
	}
	defer rows.Close()
	posts := []BlogPost{}
	for rows.Next() {
		p, err := scanBlogPost(rows)
		if err != nil {
			logErr("[Blog] scan:", err)
			continue
		}
		posts = append(posts, p)
	}
	return posts, nil
}

func (s *API) blogAdmin(ctx context.Context, username string) bool {
	return auth.IsSiteAdminName(ctx, username)
}

// ── 20-секундный лимит комментариев (global._blogCmtRate в Node) ────
var (
	blogCmtMu   sync.Mutex
	blogCmtRate = map[string]int64{}
	blogCmtCap  = 10000
)

func blogCommentRateOK(key string) bool {
	blogCmtMu.Lock()
	defer blogCmtMu.Unlock()
	if len(blogCmtRate) >= blogCmtCap {
		// Вытесняем самую старую запись, как keys().next() в JS.
		var oldestKey string
		var oldest int64 = 1 << 62
		for k, ts := range blogCmtRate {
			if ts < oldest {
				oldest, oldestKey = ts, k
			}
		}
		delete(blogCmtRate, oldestKey)
	}
	last := blogCmtRate[key]
	if now().UnixMilli()-last < 20000 {
		return false
	}
	blogCmtRate[key] = now().UnixMilli()
	return true
}

// ── Регистрация маршрутов ───────────────────────────────────────────

func (s *API) registerBlog(mux *http.ServeMux) {
	strict := platform.RateLimit(s.Limiter.Strict, "")
	// Полный AuthMiddleware вместо TokenOnly: tokenOnly проверял только
	// подпись JWT — старые токены после смены пароля, забаненные и удалённые
	// аккаунты продолжали создавать/редактировать/удалять контент.
	authMw := auth.AuthMiddleware(s.Cfg.JWTSecret)

	mux.HandleFunc("GET /api/blog", s.handleBlogList)
	mux.HandleFunc("GET /api/blog/{id}", s.handleBlogGet)

	mux.Handle("POST /api/blog", strict(authMw(http.HandlerFunc(s.handleBlogCreate))))
	mux.Handle("PATCH /api/blog/{id}", strict(authMw(http.HandlerFunc(s.handleBlogPatch))))
	mux.Handle("DELETE /api/blog/{id}", authMw(http.HandlerFunc(s.handleBlogDelete)))
	mux.Handle("POST /api/blog/{id}/delete", authMw(http.HandlerFunc(s.handleBlogDelete)))

	mux.Handle("POST /api/blog/{id}/like", strict(authMw(http.HandlerFunc(s.handleBlogLike))))

	mux.HandleFunc("GET /api/blog/{id}/comments", s.handleBlogComments)
	mux.Handle("POST /api/blog/{id}/comments", strict(authMw(http.HandlerFunc(s.handleBlogCommentCreate))))
	mux.Handle("DELETE /api/blog/{id}/comments/{cid}", authMw(http.HandlerFunc(s.handleBlogCommentDelete)))
	mux.Handle("POST /api/blog/{id}/comments/{cid}/delete", authMw(http.HandlerFunc(s.handleBlogCommentDelete)))
	mux.Handle("PATCH /api/blog/{id}/comments/{cid}", strict(authMw(http.HandlerFunc(s.handleBlogCommentPatch))))
	mux.Handle("POST /api/blog/{id}/comments/{cid}/react", strict(authMw(http.HandlerFunc(s.handleBlogCommentReact))))
	mux.Handle("POST /api/blog/{id}/comments/mod", authMw(http.HandlerFunc(s.handleBlogCommentMod)))
}

// ── GET /api/blog — список ──────────────────────────────────────────

func (s *API) handleBlogList(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := dbCtx(r)
	defer cancel()
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 0 {
		page = 0
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit < 1 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	status := q.Get("status")
	section := q.Get("section")
	sortBy := q.Get("sort")

	caller := s.viewerName(r)
	isAdmin := s.blogAdmin(ctx, caller)

	posts, err := s.loadBlogPosts(ctx)
	if err != nil {
// F-19: сбой БД больше не маскируется пустым 200.
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}

	var list []BlogPost
	for _, p := range posts {
		if p.Status == "hidden" {
			// Скрытые видны только админу и только на вкладке «Скрытые».
			if status == "hidden" && isAdmin {
				list = append(list, p)
			}
			continue
		}
		if status == "hidden" {
			continue
		}
		if p.Status != "published" {
			if caller == "" {
				continue
			}
			if !isAdmin && auth.Lower(p.Author) != caller {
				continue
			}
			if status == "drafts" {
				list = append(list, p)
			}
			continue
		}
		if status != "drafts" {
			list = append(list, p)
		}
	}

	// Раздел не фильтрует скрытые и черновики админа (см. комментарий в Node).
	bypassSection := status == "hidden" || (status == "drafts" && isAdmin)
	if !bypassSection {
		if section == "official" {
			list = filterSlice(list, func(p BlogPost) bool { return !p.Community })
		}
		if section == "community" {
			list = filterSlice(list, func(p BlogPost) bool { return p.Community })
		}
	}

	// Поиск по заголовку/тексту (>= 2 символов).
	searchQ := strings.ToLower(strings.TrimSpace(q.Get("q")))
	if len([]rune(searchQ)) >= 2 {
		list = filterSlice(list, func(p BlogPost) bool {
			return strings.Contains(strings.ToLower(p.Title), searchQ) ||
				strings.Contains(strings.ToLower(p.Body), searchQ)
		})
	}

	switch {
	case status == "drafts" || status == "hidden":
		sort.SliceStable(list, func(i, j int) bool {
			ui, uj := blogUpdOrCr(list[i]), blogUpdOrCr(list[j])
			return ui > uj
		})
	case sortBy == "popular":
		sort.SliceStable(list, func(i, j int) bool {
			si := int64(list[i].Views + list[i].Likes*3)
			sj := int64(list[j].Views + list[j].Likes*3)
			return si > sj
		})
	default:
		sort.SliceStable(list, func(i, j int) bool { return list[i].CreatedAt > list[j].CreatedAt })
	}

	// Статьи забаненных авторов скрыты для всех, кроме самого автора и админов.
	list = moderation.FilterAuthors(ctx, s.Auth.Verify(r), list, func(p BlogPost) string { return p.Author }, "all")

	start := page * limit
	end := start + limit
	if start > len(list) {
		start = len(list)
	}
	if end > len(list) {
		end = len(list)
	}
	out := make([]map[string]any, 0, end-start)
	for _, p := range list[start:end] {
		out = append(out, blogSanitize(p, false))
	}
	if out == nil {
		out = []map[string]any{}
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, map[string]any{"posts": out, "total": len(list)})
}

func blogUpdOrCr(p BlogPost) int64 {
	if p.UpdatedAt != nil {
		return *p.UpdatedAt
	}
	return p.CreatedAt
}

func filterSlice[T any](items []T, keep func(T) bool) []T {
	out := make([]T, 0, len(items))
	for _, it := range items {
		if keep(it) {
			out = append(out, it)
		}
	}
	return out
}

// ── GET /api/blog/:id — статья ──────────────────────────────────────

func (s *API) handleBlogGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := dbCtx(r)
	defer cancel()

	var p BlogPost
	found := s.blogPostByID(ctx, id, &p)
	if !found {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Статья не найдена"})
		return
	}
	// Прикрытая статья не видна вообще никому (даже автору и админу).
	if p.Status == "hidden" {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Статья не найдена"})
		return
	}
	// Статья забаненного автора видна только ему самому и админам.
	if !moderation.IsAuthorVisible(ctx, s.Auth.Verify(r), p.Author, "all") {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Статья не найдена"})
		return
	}

	caller := s.viewerName(r)
	if p.Status != "published" {
		canSee := caller != "" && (s.blogAdmin(ctx, caller) || auth.Lower(p.Author) == caller)
		if !canSee {
			platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Черновик"})
			return
		}
	}

	// Просмотр: один раз на viewer_key (аккаунт или устройство).
	if r.URL.Query().Get("noview") != "1" && p.Status == "published" {
		viewerKey := ""
		if caller != "" {
			viewerKey = "u:" + caller
		} else {
			if did := auth.EnsureDeviceID(w, r, s.Cfg.JWTSecret); did != "" {
				viewerKey = "d:" + did
			}
		}
		// F-101: гость без cookies — стабильный HMAC(IP+UA), а не новый
		// dev_<uuid> на каждый запрос (накрутка просмотров).
		if viewerKey == "" {
			viewerKey = auth.GuestViewKey(r, s.Cfg.JWTSecret)
		}
		if viewerKey != "" {
			res, err := platform.Exec(ctx,
				`INSERT INTO blog_views (viewer_key,post_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, viewerKey, p.ID)
			if err == nil {
				if n, _ := res.RowsAffected(); n == 1 {
					_, _ = platform.Exec(ctx, `UPDATE blog_posts SET views = views + 1 WHERE id = $1`, p.ID)
					p.Views++
				}
			} else {
				logErr("[Blog] view:", err)
			}
		}
	}

	liked := false
	if claims := s.Auth.Verify(r); claims != nil {
		if u, err := auth.GetUser(ctx, auth.Lower(claims.Username)); err == nil && u != nil {
			var one string
			if err := platform.QueryRow(ctx, `SELECT 1 FROM blog_likes WHERE user_id=$1 AND post_id=$2`, u.ID, p.ID).Scan(&one); err == nil {
				liked = true
			}
		}
	}

	data := blogSanitize(p, true)
	data["liked"] = liked
	platform.WriteJSONGzip(w, r, http.StatusOK, data)
}

func (s *API) blogPostByID(ctx context.Context, id string, p *BlogPost) bool {
	row := platform.QueryRow(ctx, "SELECT "+blogColumns+" FROM blog_posts WHERE id = $1", id)
	var likedBy []byte
	var updatedAt sql.NullInt64
	var status string
	err := row.Scan(&p.ID, &p.Title, &p.Body, &p.Author, &status, &p.Views, &p.Likes, &likedBy, &p.CreatedAt, &updatedAt, &p.Community)
	if err != nil {
		return false
	}
	p.Status = status
	if updatedAt.Valid {
		v := updatedAt.Int64
		p.UpdatedAt = &v
	}
	if len(likedBy) > 0 {
		_ = jsonUnmarshal(likedBy, &p.LikedBy)
	}
	return true
}

// ── POST /api/blog — создание ───────────────────────────────────────

type blogBody struct {
	Title    *string `json:"title"`
	Body     *string `json:"body"`
	Status   *string `json:"status"`
	Encoding string  `json:"encoding"`
}

func (s *API) handleBlogCreate(w http.ResponseWriter, r *http.Request) {
	var body blogBody
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	claims := auth.UserFromCtx(r)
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
	if len([]rune(title)) > blogTitleMax {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Заголовок слишком длинный (макс 200)"})
		return
	}
	if len([]rune(text)) > blogBodyMax {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Текст слишком длинный (макс 100 000 символов)"})
		return
	}

	ctx, cancel := dbCtx(r)
	defer cancel()
	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Пользователь не найден"})
		return
	}
	if user.Banned {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Заблокированные пользователи не могут создавать статьи"})
		return
	}

	isAdmin := s.blogAdmin(ctx, user.Username)
	if !isAdmin {
		dayStart := shared.LocalMidnight(now())
		var todayCount int
		// Ошибка COUNT не игнорируется (fail-open пропускал лимит при сбое БД).
		if cntErr := platform.QueryRow(ctx,
			`SELECT COUNT(*) FROM blog_posts WHERE LOWER(author) = $1 AND created_at >= $2`,
			auth.Lower(user.Username), dayStart).Scan(&todayCount); cntErr != nil {
			logErr("[Blog] daily limit:", cntErr)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		} else if todayCount >= 1 {
			platform.WriteJSON(w, http.StatusTooManyRequests, map[string]any{"error": "Можно публиковать не более 1 статьи в день. Попробуйте завтра!"})
			return
		}
	}

	postStatus := "draft"
	if body.Status != nil && (*body.Status == "published" || *body.Status == "draft") {
		postStatus = *body.Status
	}
	p := BlogPost{
		ID: uuid.NewString(), Title: strings.TrimSpace(title), Body: strings.TrimSpace(text),
		Author: user.Username, Status: postStatus, Views: 0, Likes: 0,
		LikedBy: []string{}, Community: !isAdmin, CreatedAt: now().UnixMilli(),
	}
	if _, err := platform.Exec(ctx, `
		INSERT INTO blog_posts (id, title, body, author, status, views, likes, liked_by, created_at, updated_at, community)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		p.ID, p.Title, p.Body, p.Author, p.Status, p.Views, p.Likes, "[]", p.CreatedAt, nil, p.Community); err != nil {
		logErr("[Blog] create:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	s.Bridge.SyncBlogPost(p.toSyncObject())
	platform.WriteJSON(w, http.StatusOK, blogSanitize(p, true))
}

// ── PATCH /api/blog/:id — правка ────────────────────────────────────

func (s *API) handleBlogPatch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body blogBody
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	claims := auth.UserFromCtx(r)
	caller := claims.Username

	ctx, cancel := dbCtx(r)
	defer cancel()
	var p BlogPost
	if !s.blogPostByID(ctx, id, &p) {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Статья не найдена"})
		return
	}
	isAdmin := s.blogAdmin(ctx, caller)
	if !isAdmin && auth.Lower(p.Author) != auth.Lower(caller) {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нет доступа"})
		return
	}
	if cu, err := auth.GetUser(ctx, auth.Lower(caller)); err == nil && cu != nil && cu.Banned && !isAdmin {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Заблокированные не могут редактировать статьи"})
		return
	}

	title := shared.DecodeBlogField(derefStr(body.Title), body.Encoding)
	text := shared.DecodeBlogField(derefStr(body.Body), body.Encoding)
	if body.Title != nil {
		if strings.TrimSpace(title) == "" {
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Заголовок не может быть пустым"})
			return
		}
		p.Title = truncateRunes(strings.TrimSpace(title), blogTitleMax)
	}
	if body.Body != nil {
		if strings.TrimSpace(text) == "" {
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Текст не может быть пустым"})
			return
		}
		p.Body = truncateRunes(strings.TrimSpace(text), blogBodyMax)
	}
	if body.Status != nil && (*body.Status == "published" || *body.Status == "draft" || *body.Status == "hidden") {
		// Скрывать/восстанавливать может только администратор.
		if (*body.Status == "hidden" || p.Status == "hidden") && !isAdmin {
			platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Скрывать и восстанавливать статьи может только администратор"})
			return
		}
		p.Status = *body.Status
	}
	p.UpdatedAt = ptrInt64(now().UnixMilli())
	if err := s.blogSave(ctx, &p); err != nil {
		logErr("[Blog] patch:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	s.Bridge.SyncBlogPost(p.toSyncObject())
	platform.WriteJSON(w, http.StatusOK, blogSanitize(p, true))
}

// blogSave — сохранение правок ТОЛЬКО редактируемых полей. Полный upsert
// всех колонок из снапшота затирал параллельные лайки/просмотры (lost
// update): пока шло редактирование, просмотры инкрементировались в БД и
// терялись при сохранении.
func (s *API) blogSave(ctx context.Context, p *BlogPost) error {
	var updatedAt any
	if p.UpdatedAt != nil {
		updatedAt = *p.UpdatedAt
	}
	_, err := platform.Exec(ctx, `
		UPDATE blog_posts
		SET title=$2, body=$3, status=$4, updated_at=$5, community=$6
		WHERE id=$1`,
		p.ID, p.Title, p.Body, p.Status, updatedAt, p.Community)
	return err
}

// ── DELETE /api/blog/:id (+ POST-дублёр) ────────────────────────────

func (s *API) handleBlogDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	claims := auth.UserFromCtx(r)
	caller := claims.Username

	ctx, cancel := dbCtx(r)
	defer cancel()
	var p BlogPost
	if !s.blogPostByID(ctx, id, &p) {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Статья не найдена"})
		return
	}
	if !s.blogAdmin(ctx, caller) && auth.Lower(p.Author) != auth.Lower(caller) {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нет доступа"})
		return
	}
	if _, err := platform.Exec(ctx, `DELETE FROM blog_posts WHERE id=$1`, p.ID); err != nil {
		logErr("[Blog] delete:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	_, _ = platform.Exec(ctx, `DELETE FROM blog_likes WHERE post_id=$1`, p.ID)
	_, _ = platform.Exec(ctx, `DELETE FROM blog_views WHERE post_id=$1`, p.ID)
	// Комментарии, реакции и баны комментариев — тоже, иначе остаются
	// записи, ссылающиеся на несуществующий пост.
	_, _ = platform.Exec(ctx, `DELETE FROM blog_comment_reactions WHERE comment_id IN (SELECT id FROM blog_comments WHERE post_id=$1)`, p.ID)
	_, _ = platform.Exec(ctx, `DELETE FROM blog_comments WHERE post_id=$1`, p.ID)
	_, _ = platform.Exec(ctx, `DELETE FROM blog_comment_bans WHERE post_id=$1`, p.ID)
	s.Bridge.SyncBlogPostDeleted(p.ID)
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ── POST /api/blog/:id/like ─────────────────────────────────────────

func (s *API) handleBlogLike(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Unlike bool `json:"unlike"`
	}
	_ = platform.DecodeBody(w, r, &body)

	ctx, cancel := dbCtx(r)
	defer cancel()
	var p BlogPost
	if !s.blogPostByID(ctx, id, &p) {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Статья не найдена"})
		return
	}
	if p.Status != "published" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Нельзя лайкнуть черновик"})
		return
	}
	claims := auth.UserFromCtx(r)
	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Пользователь не найден"})
		return
	}
	if user.Banned {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Заблокированные не могут ставить лайки"})
		return
	}

	// Атомарные инкременты (SET likes = likes + 1) вместо read-modify-write:
	// параллельные лайки терялись, а повторный лайк того же пользователя
	// ловил нарушение уникальности и отдавал клиенту 500.
	if body.Unlike {
		res, err := platform.Exec(ctx, `DELETE FROM blog_likes WHERE user_id=$1 AND post_id=$2`, user.ID, p.ID)
		if err != nil {
			logErr("[Blog] unlike:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
		if n, _ := res.RowsAffected(); n > 0 {
			_ = platform.QueryRow(ctx, `UPDATE blog_posts SET likes = GREATEST(likes - 1, 0) WHERE id=$1 RETURNING likes`, p.ID).Scan(&p.Likes)
		}
	} else {
		res, err := platform.Exec(ctx, `INSERT INTO blog_likes (user_id,post_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, user.ID, p.ID)
		if err != nil {
			logErr("[Blog] like:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
		if n, _ := res.RowsAffected(); n > 0 {
			_ = platform.QueryRow(ctx, `UPDATE blog_posts SET likes = likes + 1 WHERE id=$1 RETURNING likes`, p.ID).Scan(&p.Likes)
		}
	}
	s.Bridge.SyncBlogPost(p.toSyncObject())
	platform.WriteJSON(w, http.StatusOK, map[string]any{"likes": p.Likes, "liked": !body.Unlike})
}

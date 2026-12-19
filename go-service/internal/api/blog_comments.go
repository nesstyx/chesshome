// blog_comments.go — комментарии блога (порт routes/blog.js, часть 2).
package api

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"chesshome-go/internal/auth"
	"chesshome-go/internal/moderation"
	"chesshome-go/internal/platform"
	"chesshome-go/internal/shared"
)

type BlogComment struct {
	ID        string
	PostID    string
	Author    string
	Body      string
	Deleted   bool
	DeletedBy *string
	CreatedAt int64
	EditCount int
	EditedAt  *int64
}

// getCommentBan — порт getCommentBan: глобальный бан, затем локальный;
// просроченные записи удаляются на лету.
func (s *API) getCommentBan(ctx context.Context, postID, username string) (typ string, until *int64, banned bool) {
	low := auth.Lower(username)

	scanBan := func(row *sql.Row) (string, sql.NullInt64, bool) {
		var t string
		var u sql.NullInt64
		if err := row.Scan(&t, &u); err != nil {
			return "", sql.NullInt64{}, false
		}
		return t, u, true
	}

	// Глобальный бан
	row := platform.QueryRow(ctx, `SELECT type, until FROM blog_global_comment_bans WHERE username=$1`, low)
	if t, u, ok := scanBan(row); ok {
		if t == "ban" || (u.Valid && u.Int64 > now().UnixMilli()) {
			v := u.Int64
			return t, &v, true
		}
		_, _ = platform.Exec(ctx, `DELETE FROM blog_global_comment_bans WHERE username=$1`, low)
	}

	// Локальный бан
	row = platform.QueryRow(ctx, `SELECT type, until FROM blog_comment_bans WHERE post_id=$1 AND username=$2`, postID, low)
	if t, u, ok := scanBan(row); ok {
		if t == "ban" || (u.Valid && u.Int64 > now().UnixMilli()) {
			v := u.Int64
			return t, &v, true
		}
		_, _ = platform.Exec(ctx, `DELETE FROM blog_comment_bans WHERE post_id=$1 AND username=$2`, postID, low)
	}
	return "", nil, false
}

func (s *API) handleBlogComments(w http.ResponseWriter, r *http.Request) {
	postID := r.PathValue("id")
	ctx, cancel := dbCtx(r)
	defer cancel()

	var status string
	err := platform.QueryRow(ctx, `SELECT status FROM blog_posts WHERE id=$1`, postID).Scan(&status)
	if err != nil || status != "published" {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Статья не найдена"})
		return
	}

	ctx2, cancel2 := dbCtx(r)
	defer cancel2()
	caller := s.viewerName(r)

	rows, err := platform.Query(ctx2, `SELECT id, post_id, author, body, created_at, deleted, deleted_by, edit_count, edited_at FROM blog_comments WHERE post_id=$1 ORDER BY created_at ASC`, postID)
	if err != nil {
		logErr("[Blog] comments:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	type cRow struct {
		c      BlogComment
		author string
	}
	var crows []cRow
	var ids []string
	for rows.Next() {
		var c BlogComment
		var body string
		var deleted bool
		var deletedBy sql.NullString
		var editCount int
		var editedAt sql.NullInt64
		if err := rows.Scan(&c.ID, &c.PostID, &c.Author, &body, &c.CreatedAt, &deleted, &deletedBy, &editCount, &editedAt); err != nil {
			rows.Close()
			logErr("[Blog] comment scan:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
		c.Body = body
		c.Deleted = deleted
		if deletedBy.Valid {
			v := deletedBy.String
			c.DeletedBy = &v
		}
		c.EditCount = editCount
		if editedAt.Valid {
			v := editedAt.Int64
			c.EditedAt = &v
		}
		crows = append(crows, cRow{c: c, author: c.Author})
		ids = append(ids, c.ID)
	}
	rows.Close()

	// Реакции по всем комментариям статьи.
	type reactInfo struct {
		reactions map[string]int
		mine      string
	}
	byComment := map[string]reactInfo{}
	if len(ids) > 0 {
		args := []any{}
		placeholders := ""
		for i, id := range ids {
			if i > 0 {
				placeholders += ","
			}
			placeholders += "$" + strconv.Itoa(i+1)
			args = append(args, id)
		}
		q := `SELECT comment_id, emoji, COUNT(*) AS cnt FROM blog_comment_reactions WHERE comment_id IN (` + placeholders + `) GROUP BY comment_id, emoji`
		rrows, err := platform.Query(ctx2, q, args...)
		if err == nil {
			for rrows.Next() {
				var cid, emoji string
				var cnt int
				if rrows.Scan(&cid, &emoji, &cnt) == nil {
					ri := byComment[cid]
					if ri.reactions == nil {
						ri.reactions = map[string]int{}
					}
					ri.reactions[emoji] = cnt
					byComment[cid] = ri
				}
			}
			rrows.Close()
		}
		if caller != "" {
			// $1..$n заняты id комментариев, пользователь уходит в $n+1:
			// переиспользование placeholders коллизировало с $1 и ломало
			// загрузку «моей реакции» после каждого обновления страницы.
			q2 := `SELECT comment_id, emoji FROM blog_comment_reactions WHERE user_id = $1 AND comment_id = ANY($2::text[])`
			args2 := []any{caller, ids}
			mrows, err := platform.Query(ctx2, q2, args2...)
			if err == nil {
				for mrows.Next() {
					var cid, emoji string
					if mrows.Scan(&cid, &emoji) == nil {
						ri := byComment[cid]
						ri.mine = emoji
						byComment[cid] = ri
					}
				}
				mrows.Close()
			}
		}
	}

	comments := make([]map[string]any, 0, len(crows))
	for _, cr := range crows {
		c := cr.c
		var body any
		if c.Deleted {
			body = nil
		} else {
			body = c.Body
		}
		var deletedBy any
		if c.DeletedBy != nil {
			deletedBy = *c.DeletedBy
		}
		var editedAt any
		if c.EditedAt != nil {
			editedAt = *c.EditedAt
		}
		ri := byComment[c.ID]
		reactions := ri.reactions
		if reactions == nil {
			reactions = map[string]int{}
		}
		var myReaction any
		if ri.mine != "" {
			myReaction = ri.mine
		}
		comments = append(comments, map[string]any{
			"id": c.ID, "postId": c.PostID, "author": c.Author,
			"body": body, "deleted": c.Deleted, "deletedBy": deletedBy,
			"createdAt": c.CreatedAt, "editCount": c.EditCount, "editedAt": editedAt,
			"reactions": reactions, "myReaction": myReaction,
		})
	}

	// Комментарии забаненных/теневых авторов видят только они сами и админы.
	comments = moderation.FilterAuthors(r.Context(), s.Auth.Verify(r), comments, func(m map[string]any) string {
		s, _ := m["author"].(string)
		return s
	}, "all")

	var myBan any
	if caller != "" {
		typ, until, banned := s.getCommentBan(ctx2, postID, caller)
		if banned {
			var u any
			if until != nil && *until != 0 {
				u = *until
			}
			myBan = map[string]any{"type": typ, "until": u}
		}
	}

	platform.WriteJSONGzip(w, r, http.StatusOK, map[string]any{
		"comments": comments, "count": len(comments), "myBan": myBan,
	})
}

func (s *API) blogCommentAdmin(ctx context.Context, username string) bool {
	return auth.IsSiteAdminName(ctx, username)
}

func (s *API) handleBlogCommentCreate(w http.ResponseWriter, r *http.Request) {
	postID := r.PathValue("id")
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

	var status string
	err := platform.QueryRow(ctx, `SELECT status FROM blog_posts WHERE id=$1`, postID).Scan(&status)
	if err == sql.ErrNoRows || (err == nil && status != "published") {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Статья не найдена"})
		return
	}
	if err != nil {
		logErr("[Blog] comment create:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}

	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Пользователь не найден"})
		return
	}
	// Забаненному не сообщаем: комментарий публикуется, но виден только ему.

	if typ, until, banned := s.getCommentBan(ctx, postID, user.Username); banned {
		if typ == "ban" {
			platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Вы заблокированы в комментариях этого блога"})
			return
		}
		if until != nil && *until > now().UnixMilli() {
			diff := *until - now().UnixMilli()
			mins := (diff + 59999) / 60000 // Math.ceil
			platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Вы замьючены. Осталось " + strconv.FormatInt(mins, 10) + " мин.", "until": *until})
			return
		}
	}

	text := strings.TrimSpace(body.Body)
	if text == "" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Пустой комментарий"})
		return
	}
	if len([]rune(text)) > blogCommentMax {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Максимум 4000 символов"})
		return
	}

	isAdmin := s.blogCommentAdmin(ctx, user.Username)
	if !isAdmin {
		dayStart := shared.LocalMidnight(now())
		var todayCount int
		// Удалённые считаются (обход лимита удалением), ошибка COUNT —
		// fail-closed.
		if cntErr := platform.QueryRow(ctx,
			`SELECT COUNT(*) AS cnt FROM blog_comments WHERE LOWER(author)=$1 AND created_at>=$2`,
			auth.Lower(user.Username), dayStart).Scan(&todayCount); cntErr != nil {
			logErr("[BlogComments] daily limit:", cntErr)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		} else if todayCount >= 3 {
			platform.WriteJSON(w, http.StatusTooManyRequests, map[string]any{"error": "Можно оставить не более 3 комментариев в день. Возвращайтесь завтра!"})
			return
		}
	}

	if !blogCommentRateOK("blogcmt_" + auth.Lower(user.Username)) {
		platform.WriteJSON(w, http.StatusTooManyRequests, map[string]any{"error": "Не так быстро! Подождите 20 секунд"})
		return
	}

	s.Bridge.AutomodRecord(bridgeEvent(user.Username, "blog-comments", text))
	cid := uuid.NewString()
	createdAt := now().UnixMilli()
	if _, err := platform.Exec(ctx,
		`INSERT INTO blog_comments (id,post_id,author,body,created_at,deleted,edit_count) VALUES ($1,$2,$3,$4,$5,FALSE,0)`,
		cid, postID, user.Username, text, createdAt); err != nil {
		logErr("[Blog] comment insert:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}

	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "comment": map[string]any{
		"id": cid, "postId": postID, "author": user.Username,
		"body": text, "deleted": false, "deletedBy": nil, "createdAt": createdAt,
		"editCount": 0, "editedAt": nil, "reactions": map[string]int{}, "myReaction": nil,
	}})
}

func (s *API) blogCommentByID(ctx context.Context, cid, postID string) (*BlogComment, error) {
	row := platform.QueryRow(ctx,
		`SELECT id, post_id, author, body, created_at, deleted, deleted_by, edit_count, edited_at FROM blog_comments WHERE id=$1 AND post_id=$2`, cid, postID)
	var c BlogComment
	var body string
	var deleted bool
	var deletedBy sql.NullString
	var editCount int
	var editedAt sql.NullInt64
	err := row.Scan(&c.ID, &c.PostID, &c.Author, &body, &c.CreatedAt, &deleted, &deletedBy, &editCount, &editedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	c.Body = body
	c.Deleted = deleted
	if deletedBy.Valid {
		v := deletedBy.String
		c.DeletedBy = &v
	}
	c.EditCount = editCount
	if editedAt.Valid {
		v := editedAt.Int64
		c.EditedAt = &v
	}
	return &c, nil
}

func (s *API) handleBlogCommentDelete(w http.ResponseWriter, r *http.Request) {
	postID := r.PathValue("id")
	cid := r.PathValue("cid")
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()

	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Пользователь не найден"})
		return
	}
	c, err := s.blogCommentByID(ctx, cid, postID)
	if err != nil {
		logErr("[Blog] comment delete:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	if c == nil {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Комментарий не найден"})
		return
	}
	isAdmin := s.blogCommentAdmin(ctx, user.Username)
	isAuthor := auth.Lower(c.Author) == auth.Lower(user.Username)
	if !isAdmin && !isAuthor {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нет прав"})
		return
	}
	var deletedBy any
	if isAdmin && !isAuthor {
		deletedBy = user.Username
	}
	if _, err := platform.Exec(ctx, `UPDATE blog_comments SET deleted=TRUE, deleted_by=$1 WHERE id=$2`, deletedBy, cid); err != nil {
		logErr("[Blog] comment delete:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "deletedBy": deletedBy})
}

func (s *API) handleBlogCommentPatch(w http.ResponseWriter, r *http.Request) {
	postID := r.PathValue("id")
	cid := r.PathValue("cid")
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
	if err != nil || user == nil {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Пользователь не найден"})
		return
	}
	if user.Banned {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Вы заблокированы"})
		return
	}
	c, err := s.blogCommentByID(ctx, cid, postID)
	if err != nil {
		logErr("[Blog] comment patch:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	if c == nil {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Комментарий не найден"})
		return
	}
	if c.Deleted {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Нельзя редактировать удалённый комментарий"})
		return
	}
	isAuthor := auth.Lower(c.Author) == auth.Lower(user.Username)
	isAdmin := s.blogCommentAdmin(ctx, user.Username)
	if !isAuthor && !isAdmin {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нет прав"})
		return
	}
	if !isAdmin && c.EditCount >= 2 {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Комментарий можно редактировать не более 2 раз"})
		return
	}
	text := strings.TrimSpace(body.Body)
	if text == "" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Текст не может быть пустым"})
		return
	}
	if len([]rune(text)) > blogCommentMax {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Максимум 4000 символов"})
		return
	}
	newEditCount := c.EditCount + 1
	editedAt := now().UnixMilli()
	if _, err := platform.Exec(ctx, `UPDATE blog_comments SET body=$1, edit_count=$2, edited_at=$3 WHERE id=$4`, text, newEditCount, editedAt, cid); err != nil {
		logErr("[Blog] comment patch:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "body": text, "editCount": newEditCount, "editedAt": editedAt})
}

func (s *API) handleBlogCommentReact(w http.ResponseWriter, r *http.Request) {
	postID := r.PathValue("id")
	cid := r.PathValue("cid")
	var body struct {
		Emoji string `json:"emoji"`
	}
	_ = platform.DecodeBody(w, r, &body)
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()

	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil || user.Banned {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нет доступа"})
		return
	}
	var deleted bool
	err = platform.QueryRow(ctx, `SELECT deleted FROM blog_comments WHERE id=$1 AND post_id=$2`, cid, postID).Scan(&deleted)
	if err == sql.ErrNoRows || (err == nil && deleted) {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Комментарий не найден"})
		return
	}
	if err != nil {
		logErr("[Blog] react:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}

	// user_id в blog_comment_reactions хранится как lowercase-ник
	// (см. INSERT ... user.username.toLowerCase() в Node).
	uid := auth.Lower(user.Username)

	if body.Emoji == "" {
		if _, err := platform.Exec(ctx, `DELETE FROM blog_comment_reactions WHERE comment_id=$1 AND user_id=$2`, cid, uid); err != nil {
			logErr("[Blog] react:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
		reactions, err := s.blogReactCounts(ctx, cid)
		if err != nil {
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
		platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": true, "reactions": reactions, "myReaction": nil})
		return
	}
	allowed := false
	for _, e := range blogReactEmojis {
		if e == body.Emoji {
			allowed = true
		}
	}
	if !allowed {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Неверный эмоджи"})
		return
	}
	if _, err := platform.Exec(ctx,
		`INSERT INTO blog_comment_reactions (comment_id,user_id,emoji) VALUES ($1,$2,$3)
                 ON CONFLICT (comment_id,user_id) DO UPDATE SET emoji=$3`, cid, uid, body.Emoji); err != nil {
		logErr("[Blog] react:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	reactions, err := s.blogReactCounts(ctx, cid)
	if err != nil {
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "reactions": reactions, "myReaction": body.Emoji})
}

func (s *API) blogReactCounts(ctx context.Context, cid string) (map[string]int, error) {
	rows, err := platform.Query(ctx, `SELECT emoji, COUNT(*) as cnt FROM blog_comment_reactions WHERE comment_id=$1 GROUP BY emoji`, cid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var emoji string
		var cnt int
		if err := rows.Scan(&emoji, &cnt); err != nil {
			return nil, err
		}
		out[emoji] = cnt
	}
	return out, rows.Err()
}

func (s *API) handleBlogCommentMod(w http.ResponseWriter, r *http.Request) {
	postID := r.PathValue("id")
	var body struct {
		Action   string `json:"action"`
		Username string `json:"username"`
		Global   bool   `json:"global"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()

	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil || !s.blogCommentAdmin(ctx, user.Username) {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нет прав"})
		return
	}
	if body.Action == "" || body.Username == "" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Укажите action и username"})
		return
	}
	target := auth.Lower(body.Username)
	if s.blogCommentAdmin(ctx, target) {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нельзя банить администратора"})
		return
	}

	if body.Action == "unban" {
		if body.Global {
			_, _ = platform.Exec(ctx, `DELETE FROM blog_global_comment_bans WHERE username=$1`, target)
		} else {
			_, _ = platform.Exec(ctx, `DELETE FROM blog_comment_bans WHERE post_id=$1 AND username=$2`, postID, target)
		}
		platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}

	typ := "mute"
	if body.Action == "ban" {
		typ = "ban"
	}
	var until any
	createdAt := now().UnixMilli()
	if typ == "mute" {
		until = now().UnixMilli() + 60*60*1000
	}

	if body.Global {
		if _, err := platform.Exec(ctx,
			`INSERT INTO blog_global_comment_bans (username,type,until,created_at) VALUES ($1,$2,$3,$4)
                         ON CONFLICT (username) DO UPDATE SET type=$2,until=$3,created_at=$4`,
			target, typ, until, createdAt); err != nil {
			logErr("[Blog] mod:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
	} else {
		if _, err := platform.Exec(ctx,
			`INSERT INTO blog_comment_bans (post_id,username,type,until,created_at) VALUES ($1,$2,$3,$4,$5)
                         ON CONFLICT (post_id,username) DO UPDATE SET type=$3,until=$4,created_at=$5`,
			postID, target, typ, until, createdAt); err != nil {
			logErr("[Blog] mod:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "type": typ, "until": until, "global": body.Global})
}

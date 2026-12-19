// news_comments.go — комментарии новостей + /api/upload (порт routes/news.js).
package api

import (
	"bytes"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"context"
	"database/sql"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"

	"chesshome-go/internal/auth"
	"chesshome-go/internal/moderation"
	"chesshome-go/internal/platform"
	"chesshome-go/internal/shared"
)

// ── 20-секундный лимит (global._newsCmtRate в Node) ─────────────────
var (
	newsCmtMu   sync.Mutex
	newsCmtRate map[string]int64
)

func init() { newsCmtRate = map[string]int64{} }

func newsCommentRateOK(key string) bool {
	newsCmtMu.Lock()
	defer newsCmtMu.Unlock()
	if len(newsCmtRate) >= 10000 {
		var oldestKey string
		var oldest int64 = 1 << 62
		for k, ts := range newsCmtRate {
			if ts < oldest {
				oldest, oldestKey = ts, k
			}
		}
		delete(newsCmtRate, oldestKey)
	}
	last := newsCmtRate[key]
	if now().UnixMilli()-last < 20000 {
		return false
	}
	newsCmtRate[key] = now().UnixMilli()
	return true
}

// getNewsCommentMute — активный мьют или удаление просроченного.
func (s *API) getNewsCommentMute(ctx context.Context, postID, username string) (*int64, bool) {
	uname := auth.Lower(username)
	var until int64
	err := platform.QueryRow(ctx,
		`SELECT until FROM news_comment_mutes WHERE post_id=$1 AND username=$2`, postID, uname).Scan(&until)
	if err != nil {
		return nil, false
	}
	if until > now().UnixMilli() {
		return &until, true
	}
	_, _ = platform.Exec(ctx, `DELETE FROM news_comment_mutes WHERE post_id=$1 AND username=$2`, postID, uname)
	return nil, false
}

func (s *API) handleNewsComments(w http.ResponseWriter, r *http.Request) {
	postID := r.PathValue("id")
	ctx, cancel := dbCtx(r)
	defer cancel()

	var status string
	err := platform.QueryRow(ctx, `SELECT status FROM news_posts WHERE id=$1`, postID).Scan(&status)
	if err != nil || status != "published" {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Новость не найдена"})
		return
	}

	caller := s.viewerName(r)
	rows, err := platform.Query(ctx,
		`SELECT id, post_id, author, body, created_at, deleted, deleted_by FROM news_comments WHERE post_id=$1 ORDER BY created_at ASC`, postID)
	if err != nil {
		logErr("[News] comments:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	type nRow struct {
		id, postID, author, body string
		createdAt                int64
		deleted                  bool
		deletedBy                *string
	}
	var crows []nRow
	for rows.Next() {
		var n nRow
		var deletedBy sql.NullString
		if err := rows.Scan(&n.id, &n.postID, &n.author, &n.body, &n.createdAt, &n.deleted, &deletedBy); err != nil {
			rows.Close()
			logErr("[News] comment scan:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
		if deletedBy.Valid {
			v := deletedBy.String
			n.deletedBy = &v
		}
		crows = append(crows, n)
	}
	rows.Close()

	comments := []map[string]any{}
	for _, c := range crows {
		var body any
		if c.deleted {
			body = nil
		} else {
			body = c.body
		}
		var deletedBy any
		if c.deletedBy != nil {
			deletedBy = *c.deletedBy
		}
		comments = append(comments, map[string]any{
			"id": c.id, "postId": c.postID, "author": c.author,
			"body": body, "deleted": c.deleted, "deletedBy": deletedBy,
			"createdAt": c.createdAt,
		})
	}
	comments = moderation.FilterAuthors(r.Context(), s.Auth.Verify(r), comments, func(m map[string]any) string {
		s, _ := m["author"].(string)
		return s
	}, "all")

	var myBan any
	if caller != "" {
		if until, ok := s.getNewsCommentMute(ctx, postID, caller); ok {
			myBan = map[string]any{"type": "mute", "until": *until}
		}
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, map[string]any{
		"comments": comments, "count": len(comments), "myBan": myBan,
	})
}

func (s *API) handleNewsCommentCreate(w http.ResponseWriter, r *http.Request) {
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
	err := platform.QueryRow(ctx, `SELECT status FROM news_posts WHERE id=$1`, postID).Scan(&status)
	if err == sql.ErrNoRows || (err == nil && status != "published") {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Новость не найдена"})
		return
	}
	if err != nil {
		logErr("[News] comment create:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}

	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Пользователь не найден"})
		return
	}

	if until, ok := s.getNewsCommentMute(ctx, postID, user.Username); ok {
		diff := *until - now().UnixMilli()
		mins := (diff + 59999) / 60000
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Вы замьючены. Осталось " + strconv.FormatInt(mins, 10) + " мин.", "until": *until})
		return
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

	if !s.isNewsOwner(user.Username) {
		dayStart := shared.LocalMidnight(now())
		var todayCount int
		// Удалённые считаются (иначе лимит обходился удалением своих
		// комментариев), ошибка COUNT не игнорируется (fail-closed).
		if cntErr := platform.QueryRow(ctx,
			`SELECT COUNT(*) AS cnt FROM news_comments WHERE LOWER(author)=$1 AND created_at>=$2`,
			auth.Lower(user.Username), dayStart).Scan(&todayCount); cntErr != nil {
			logErr("[NewsComments] daily limit:", cntErr)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		} else if todayCount >= 10 {
			platform.WriteJSON(w, http.StatusTooManyRequests, map[string]any{"error": "Можно оставить не более 10 комментариев в день. Возвращайтесь завтра!"})
			return
		}
	}

	if !newsCommentRateOK("newscmt_" + auth.Lower(user.Username)) {
		platform.WriteJSON(w, http.StatusTooManyRequests, map[string]any{"error": "Не так быстро! Подождите 20 секунд"})
		return
	}

	s.Bridge.AutomodRecord(bridgeEvent(user.Username, "news-comments", text))
	cid := uuid.NewString()
	createdAt := now().UnixMilli()
	if _, err := platform.Exec(ctx,
		`INSERT INTO news_comments (id,post_id,author,body,created_at,deleted) VALUES ($1,$2,$3,$4,$5,FALSE)`,
		cid, postID, user.Username, text, createdAt); err != nil {
		logErr("[News] comment insert:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "comment": map[string]any{
		"id": cid, "postId": postID, "author": user.Username,
		"body": text, "deleted": false, "deletedBy": nil, "createdAt": createdAt,
	}})
}

func (s *API) handleNewsCommentDelete(w http.ResponseWriter, r *http.Request) {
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
	var author string
	err = platform.QueryRow(ctx, `SELECT author FROM news_comments WHERE id=$1 AND post_id=$2`, cid, postID).Scan(&author)
	if err == sql.ErrNoRows {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Комментарий не найден"})
		return
	}
	if err != nil {
		logErr("[News] comment delete:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	isOwnerCaller := s.isNewsOwner(user.Username)
	isAuthor := auth.Lower(author) == auth.Lower(user.Username)
	if !isOwnerCaller && !isAuthor {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нет прав"})
		return
	}
	var deletedBy any
	if isOwnerCaller && !isAuthor {
		deletedBy = user.Username
	}
	if _, err := platform.Exec(ctx, `UPDATE news_comments SET deleted=TRUE, deleted_by=$1 WHERE id=$2`, deletedBy, cid); err != nil {
		logErr("[News] comment delete:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "deletedBy": deletedBy})
}

func (s *API) handleNewsCommentMod(w http.ResponseWriter, r *http.Request) {
	postID := r.PathValue("id")
	var body struct {
		Action   string `json:"action"`
		Username string `json:"username"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()

	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil || !s.isNewsOwner(user.Username) {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нет прав"})
		return
	}
	if body.Action == "" || body.Username == "" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Укажите action и username"})
		return
	}
	target := auth.Lower(body.Username)
	if s.isNewsOwner(target) {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нельзя замьютить владельца"})
		return
	}
	if body.Action == "unmute" {
		if _, err := platform.Exec(ctx, `DELETE FROM news_comment_mutes WHERE post_id=$1 AND username=$2`, postID, target); err != nil {
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
		platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	if body.Action != "mute" {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Неверное действие"})
		return
	}
	until := now().UnixMilli() + 60*60*1000
	createdAt := now().UnixMilli()
	if _, err := platform.Exec(ctx,
		`INSERT INTO news_comment_mutes (post_id,username,until,created_at) VALUES ($1,$2,$3,$4)
		 ON CONFLICT (post_id,username) DO UPDATE SET until=$3,created_at=$4`,
		postID, target, until, createdAt); err != nil {
		logErr("[News] mod:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "type": "mute", "until": until})
}

// ── POST /api/upload — обложки новостей (multer-паритет) ────────────

const uploadMaxBytes = 5 * 1024 * 1024

var uploadMimeRe = regexp.MustCompile(`^image/(jpeg|png|gif|webp)$`)

func (s *API) handleUpload(w http.ResponseWriter, r *http.Request) {
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()
	if !s.isNewsAuthorUser(ctx, claims.Username) {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Только авторы новостей могут загружать изображения"})
		return
	}

	// Тело ограничено 5 МБ (multer limits.fileSize); +запас на multipart-рамку.
	r.Body = http.MaxBytesReader(w, r.Body, uploadMaxBytes+64*1024)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		// MaxBytesError → 'File too large' (сообщение multer по умолчанию).
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "File too large"})
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Файл не передан"})
		return
	}
	defer file.Close()

	// fileFilter: только image/jpeg|png|gif|webp по заявленному mimetype.
	if !uploadMimeRe.MatchString(header.Header.Get("Content-Type")) {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Разрешены только изображения (jpeg, png, gif, webp)"})
		return
	}
	if header.Size > uploadMaxBytes {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "File too large"})
		return
	}

	// Читаем файл (не больше лимита).
	buf, err := io.ReadAll(io.LimitReader(file, uploadMaxBytes+1))
	if err != nil {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "File too large"})
		return
	}
	if len(buf) > uploadMaxBytes {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "File too large"})
		return
	}

	ext := sniffImageExt(buf)
	if ext == "" {
		// Не изображение — multer бы прошёл mimetype-фильтр только для
		// честных деклараций; здесь содержимое не совпало.
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Файл не является изображением"})
		return
	}

	// F-44: декодируем ЗАГОЛОВОК изображения — маленький файл с гигантскими
	// размерами (decompression bomb) дорог для браузера; ограничиваем пиксели.
	// webp stdlib-декодера нет — для него действует только лимит байтов выше.
	if ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".gif" {
		cfgImg, _, derr := image.DecodeConfig(bytes.NewReader(buf))
		if derr != nil {
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Файл не является корректным изображением"})
			return
		}
		const maxPixels = 40_000_000 // 40 Мп
		if cfgImg.Width <= 0 || cfgImg.Height <= 0 || int64(cfgImg.Width)*int64(cfgImg.Height) > maxPixels {
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Слишком большие размеры изображения"})
			return
		}
	}

	uploadsDir := filepath.Join(s.Cfg.PublicDir, "uploads")
	if err := os.MkdirAll(uploadsDir, 0o755); err != nil {
		logErr("[Upload] mkdir:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	filename := itoaTS(now().UnixMilli()) + "_" + uuid.NewString() + ext
	if err := os.WriteFile(filepath.Join(uploadsDir, filename), buf, 0o644); err != nil {
		logErr("[Upload] write:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"url": "/uploads/" + filename})
}

func itoaTS(n int64) string {
	return strconv.FormatInt(n, 10)
}

// sniffImageExt — magic bytes (sniffImageMime в news.js): jpeg/png/gif/webp
// (+проверка 'WEBP' на смещении 8). Пусто → не изображение.
func sniffImageExt(b []byte) string {
	if len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF {
		return ".jpg"
	}
	if len(b) >= 4 && b[0] == 0x89 && b[1] == 0x50 && b[2] == 0x4E && b[3] == 0x47 {
		return ".png"
	}
	if len(b) >= 4 && b[0] == 0x47 && b[1] == 0x49 && b[2] == 0x46 && b[3] == 0x38 {
		return ".gif"
	}
	if len(b) >= 12 && b[0] == 0x52 && b[1] == 0x49 && b[2] == 0x46 && b[3] == 0x46 &&
		b[8] == 0x57 && b[9] == 0x45 && b[10] == 0x42 && b[11] == 0x50 {
		return ".webp"
	}
	return ""
}

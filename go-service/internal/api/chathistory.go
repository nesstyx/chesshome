// chathistory.go — порт server/chat_history.js: постраничная история
// общего чата. В БД chat_messages лежат ВСЕ сообщения; отдаём страницы
// назад по курсору (before/beforeId). Сообщения теневого бана видят
// только их автор и админы.
package api

import (
	"database/sql"
	"net/http"
	"strconv"
	"strings"

	"chesshome-go/internal/auth"
	"chesshome-go/internal/platform"
)

const (
	chatHistPageDefault = 50
	chatHistPageMax     = 100
)

func (s *API) registerChatHistory(mux *http.ServeMux) {
	mux.Handle("GET /api/chat/history",
		platform.RateLimit(s.Limiter.ChatHist, "")(http.HandlerFunc(s.handleChatHistory)))
}

func (s *API) handleChatHistory(w http.ResponseWriter, r *http.Request) {
	before, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("before")), 10, 64)
	if err != nil || before <= 0 {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Некорректный параметр before"})
		return
	}
	beforeID := truncateRunes(r.URL.Query().Get("beforeId"), 64)
	limit := parseIntQuery(r.URL.Query().Get("limit"))
	if limit < 1 {
		limit = chatHistPageDefault
	}
	if limit > chatHistPageMax {
		limit = chatHistPageMax
	}

	// Кто смотрит — как в /api/chat: теневой бан видят автор и админы.
	viewerLow := ""
	isAdmin := false
	if tok := s.Auth.Verify(r); tok != nil {
		viewerLow = auth.Lower(tok.Username)
		if u, err := auth.GetUser(r.Context(), viewerLow); err == nil && u != nil && u.Role == "admin" {
			isAdmin = true
		}
	}

	ctx, cancel := dbCtx(r)
	defer cancel()
	// limit+1 — узнаём, есть ли ещё что-то старее.
	rows, err := platform.Query(ctx, `
		SELECT id, username, message, role, timestamp, shadow_hidden, emoji, vip
		  FROM chat_messages
		 WHERE (timestamp < $1::bigint OR (timestamp = $1::bigint AND id::text < $2::text))
		   AND (COALESCE(shadow_hidden, FALSE) = FALSE OR $3::boolean OR LOWER(username) = $4::text)
		 ORDER BY timestamp DESC, id::text DESC
		 LIMIT $5`,
		before, beforeID, isAdmin, viewerLow, limit+1)
	if err != nil {
		logErr("[ChatHistory]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка загрузки истории"})
		return
	}
	type mRow struct {
		id, username, message, role string
		timestamp                   int64
		shadowHidden                bool
		emoji                       sql.NullString
		vip                         bool
	}
	var raw []mRow
	for rows.Next() {
		var m mRow
		var shadowHidden sql.NullBool
		if rows.Scan(&m.id, &m.username, &m.message, &m.role, &m.timestamp, &shadowHidden, &m.emoji, &m.vip) == nil {
			m.shadowHidden = shadowHidden.Bool
			raw = append(raw, m)
		}
	}
	rows.Close()

	hasMore := len(raw) > limit
	if len(raw) > limit {
		raw = raw[:limit]
	}
	// от старых к новым
	messages := []map[string]any{}
	for i := len(raw) - 1; i >= 0; i-- {
		m := raw[i]
		emoji := ""
		if m.emoji.Valid {
			emoji = m.emoji.String
		}
		messages = append(messages, map[string]any{
			"id": m.id, "username": m.username, "message": m.message,
			"role": m.role, "timestamp": m.timestamp,
			"shadowHidden": m.shadowHidden, "emoji": emoji, "vip": m.vip,
		})
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, map[string]any{"messages": messages, "hasMore": hasMore})
}

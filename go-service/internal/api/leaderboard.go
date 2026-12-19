// leaderboard.go — GET /api/leaderboard (порт routes/misc.js, только
// лидерборд; online/ping/chat-виджеты остаются в Node).
package api

import (
	"net/http"

	"chesshome-go/internal/auth"
	"chesshome-go/internal/platform"
)

func (s *API) registerLeaderboard(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/leaderboard", s.handleLeaderboard)
}

func (s *API) handleLeaderboard(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := dbCtx(r)
	defer cancel()
	rows, err := platform.Query(ctx, "SELECT "+auth.UserColumns()+" FROM users ORDER BY rating DESC LIMIT 50")
	if err != nil {
		logErr("[Leaderboard]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка"})
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		u, uerr := auth.RowToUser(rows.Scan)
		if uerr != nil || u == nil {
			continue
		}
		m := auth.SanitizeUser(u, false)
		m["online"] = s.Bridge.IsOnline(u.Username) // onlineUsers.has(row.username)
		out = append(out, m)
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, out)
}

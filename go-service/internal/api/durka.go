// durka.go — порт server/routes/durka.js: внешние турниры «дурки»,
// результаты принимает скрипт hi.py по ключу DURKA_ADMIN_KEY (x-durka-key).
package api

import (
	"database/sql"
	"net/http"

	"chesshome-go/internal/auth"
	"chesshome-go/internal/platform"
)

func (s *API) registerDurka(mux *http.ServeMux) {
	strict := platform.RateLimit(s.Limiter.Strict, "Слишком много запросов.")
	mux.HandleFunc("GET /api/durka/leaderboard", s.handleDurkaLeaderboard)
	mux.HandleFunc("GET /api/durka/tournaments", s.handleDurkaTournaments)
	mux.Handle("POST /api/durka/add-tournament", strict(http.HandlerFunc(s.handleDurkaAddTournament)))
}

func (s *API) handleDurkaLeaderboard(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := dbCtx(r)
	defer cancel()
	rows, err := platform.Query(ctx,
		`SELECT username, points, tournaments FROM durka_players WHERE points > 0 ORDER BY points DESC, tournaments DESC LIMIT 200`)
	if err != nil {
		logErr("[Durka]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка"})
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	i := 0
	for rows.Next() {
		var username string
		var points, tournaments int
		if rows.Scan(&username, &points, &tournaments) != nil {
			continue
		}
		i++
		out = append(out, map[string]any{
			"rank":        i,
			"username":    username,
			"points":      points,
			"tournaments": tournaments,
		})
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, out)
}

func (s *API) handleDurkaTournaments(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := dbCtx(r)
	defer cancel()
	rows, err := platform.Query(ctx,
		`SELECT id, name, url, players, created_at FROM durka_tournaments ORDER BY created_at DESC LIMIT 100`)
	if err != nil {
		logErr("[Durka]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка"})
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, name string
		var url sql.NullString
		var players int
		var createdAt int64
		if rows.Scan(&id, &name, &url, &players, &createdAt) != nil {
			continue
		}
		var urlVal any
		if url.Valid {
			urlVal = url.String
		}
		out = append(out, map[string]any{
			"id": id, "name": name, "url": urlVal, "players": players, "createdAt": createdAt,
		})
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, out)
}

func (s *API) handleDurkaAddTournament(w http.ResponseWriter, r *http.Request) {
	// Ключ скрипта (constant-time сравнение).
	key := s.Cfg.DurkaAdminKey
	if key == "" {
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "DURKA_ADMIN_KEY не настроен на сервере"})
		return
	}
	if !platform.SafeSecretEqual(r.Header.Get("x-durka-key"), key) {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Неверный ключ"})
		return
	}

	var body struct {
		TournamentID string `json:"tournamentId"`
		Name         string `json:"name"`
		URL          string `json:"url"`
		Results      []struct {
			Username string   `json:"username"`
			Points   float64  `json:"points"`
			Rank     *float64 `json:"rank"`
		} `json:"results"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	if body.TournamentID == "" || len(body.Results) == 0 {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "tournamentId и results обязательны"})
		return
	}

	ctx, cancel := dbCtx(r)
	defer cancel()

	var alreadyID string
	already := platform.QueryRow(ctx, `SELECT id FROM durka_tournaments WHERE id = $1`, body.TournamentID).Scan(&alreadyID) == nil
	if already && r.URL.Query().Get("force") != "1" {
		platform.WriteJSON(w, http.StatusConflict, map[string]any{"error": "Этот турнир уже засчитан в лидерборд", "tournamentId": body.TournamentID})
		return
	}

	type cleanedRow struct {
		username string
		points   int
		rank     any
	}
	cleaned := []cleanedRow{}
	for _, rr := range body.Results {
		username := rr.Username
		points := int(rr.Points)
		var rank any
		if rr.Rank != nil {
			rank = int(*rr.Rank)
		}
		if username != "" {
			cleaned = append(cleaned, cleanedRow{username: username, points: points, rank: rank})
		}
	}
	if len(cleaned) == 0 {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Пустой список результатов"})
		return
	}
	// Дедупликация по нижнему регистру: дубль игрока в одном JSON ломал
	// транзакцию конфликтом PK и удваивал счётчик турниров.
	seenDurka := map[string]bool{}
	deduped := cleaned[:0]
	for _, c := range cleaned {
		low := auth.Lower(c.username)
		if seenDurka[low] {
			continue
		}
		seenDurka[low] = true
		deduped = append(deduped, c)
	}
	cleaned = deduped

	err := platform.WithTransaction(ctx, func(tx *sql.Tx) error {
		// Пересчёт (force=1): вычитаем старый вклад.
		if already {
			oldRows, err := tx.QueryContext(ctx,
				`SELECT username_low, points FROM durka_tournament_results WHERE tournament_id = $1`, body.TournamentID)
			if err != nil {
				return err
			}
			type oldRow struct {
				low    string
				points int
			}
			var olds []oldRow
			for oldRows.Next() {
				var o oldRow
				if oldRows.Scan(&o.low, &o.points) == nil {
					olds = append(olds, o)
				}
			}
			oldRows.Close()
			for _, o := range olds {
				if _, err := tx.ExecContext(ctx,
					`UPDATE durka_players SET points = GREATEST(points - $1, 0), tournaments = GREATEST(tournaments - 1, 0) WHERE username_low = $2`,
					o.points, o.low); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM durka_tournament_results WHERE tournament_id = $1`, body.TournamentID); err != nil {
				return err
			}
		}
		for _, rr := range cleaned {
			low := lowerOf(rr.username)
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO durka_tournament_results (tournament_id, username_low, username, points, rank)
				 VALUES ($1, $2, $3, $4, $5)`,
				body.TournamentID, low, rr.username, rr.points, rr.rank); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO durka_players (username_low, username, points, tournaments, updated_at)
				 VALUES ($1, $2, $3, 1, $4)
				 ON CONFLICT (username_low) DO UPDATE SET
				   username = EXCLUDED.username,
				   points = durka_players.points + EXCLUDED.points,
				   tournaments = durka_players.tournaments + 1,
				   updated_at = EXCLUDED.updated_at`,
				low, rr.username, rr.points, now().UnixMilli()); err != nil {
				return err
			}
		}
		name := body.Name
		if name == "" {
			name = body.TournamentID
		}
		url := body.URL
		if url == "" {
			url = ""
		}
		var urlArg any
		if url != "" {
			urlArg = url
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO durka_tournaments (id, name, url, players, added_by, created_at)
			 VALUES ($1, $2, $3, $4, $5, $6)
			 ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, url = EXCLUDED.url, players = EXCLUDED.players, created_at = durka_tournaments.created_at`,
			body.TournamentID, name, urlArg, len(cleaned), "hi.py", now().UnixMilli()); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		logErr("[Durka] add-tournament error:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "tournamentId": body.TournamentID, "playersAdded": len(cleaned)})
}

func lowerOf(s string) string {
	return auth.Lower(s)
}

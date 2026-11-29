// stats.go — GET /api/stats (порт routes/stats.js): 24 выборки за запрос,
// кэш 60 секунд, одновременные запросы делят одну пересборку.
package api

import (
	"database/sql"
	"net/http"
	"sync"
	"time"

	"chesshome-go/internal/platform"
)

const statsTTL = 60 * time.Second

var (
	statsMu       sync.Mutex
	statsData     map[string]any
	statsTS       time.Time
	statsBuilding chan struct{} // «обещание» идущей пересборки
)

func (s *API) registerStats(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/stats", s.handleStats)
}

func (s *API) handleStats(w http.ResponseWriter, r *http.Request) {
	statsMu.Lock()
	if statsData != nil && time.Since(statsTS) < statsTTL {
		data := statsData
		statsMu.Unlock()
		platform.WriteJSONGzip(w, r, http.StatusOK, data)
		return
	}
	// Одновременные запросы делят одну пересборку (statsCache.pending).
	var leader bool
	var ch chan struct{}
	if statsBuilding == nil {
		ch = make(chan struct{})
		statsBuilding = ch
		leader = true
	} else {
		ch = statsBuilding
	}
	statsMu.Unlock()

	if leader {
		data, err := s.buildStats(r)
		statsMu.Lock()
		if err == nil {
			statsData = data
			statsTS = time.Now()
		}
		statsBuilding = nil
		statsMu.Unlock()
		close(ch)
		if err != nil {
			logErr("[Stats]", err)
			statsMu.Lock()
			cached := statsData
			statsMu.Unlock()
			if cached != nil {
				// при сбое БД — прошлая версия (как в Node)
				platform.WriteJSONGzip(w, r, http.StatusOK, cached)
				return
			}
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка"})
			return
		}
		platform.WriteJSONGzip(w, r, http.StatusOK, data)
		return
	}

	// Ждём завершения идущей пересборки.
	<-ch
	statsMu.Lock()
	data := statsData
	statsMu.Unlock()
	if data == nil {
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка"})
		return
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, data)
}

func (s *API) buildStats(r *http.Request) (map[string]any, error) {
	ctx, cancel := dbCtx(r)
	defer cancel()

	var users, games, dm, chat, clubChat, blogPosts, blogComments, blogLikes, blogViews int
	var forums, forumReplies, tournaments, clubsN, puzzleAttempts, puzzleSolved int
	var err error

	counts := []string{
		"SELECT COUNT(*) FROM users",
		"SELECT COUNT(*) FROM games",
		"SELECT COUNT(*) FROM dm_messages",
		"SELECT COUNT(*) FROM chat_messages",
		"SELECT COUNT(*) FROM club_chat_messages",
		"SELECT COUNT(*) FROM blog_posts",
		"SELECT COUNT(*) FROM blog_comments",
		"SELECT COUNT(*) FROM blog_likes",
		"SELECT COUNT(*) FROM blog_views",
		"SELECT COUNT(*) FROM forum_threads",
		"SELECT COUNT(*) FROM forum_replies",
		"SELECT COUNT(*) FROM tournaments",
		"SELECT COUNT(*) FROM clubs",
		"SELECT COUNT(*) FROM puzzle_attempts",
		"SELECT COUNT(*) FROM puzzle_attempts WHERE correct=true",
	}
	slots := []*int{&users, &games, &dm, &chat, &clubChat, &blogPosts, &blogComments, &blogLikes, &blogViews, &forums, &forumReplies, &tournaments, &clubsN, &puzzleAttempts, &puzzleSolved}
	for i, q := range counts {
		if err = platform.QueryRow(ctx, q).Scan(slots[i]); err != nil {
			return nil, err
		}
	}

	var topRating, topPuzzle, topGames, gamesByTC, gamesByResult, regByDay, gamesByDay *sql.Rows
	if topRating, err = platform.Query(ctx, "SELECT username, rating FROM users ORDER BY rating DESC LIMIT 5"); err != nil {
		return nil, err
	}
	defer topRating.Close()
	if topPuzzle, err = platform.Query(ctx, "SELECT username, puzzle_rating FROM users WHERE puzzle_attempted > 0 ORDER BY puzzle_rating DESC LIMIT 5"); err != nil {
		return nil, err
	}
	defer topPuzzle.Close()
	if topGames, err = platform.Query(ctx, "SELECT username, games_played FROM users ORDER BY games_played DESC LIMIT 5"); err != nil {
		return nil, err
	}
	defer topGames.Close()
	if gamesByTC, err = platform.Query(ctx, "SELECT time_control, COUNT(*) as cnt FROM games WHERE time_control IS NOT NULL GROUP BY time_control ORDER BY cnt DESC LIMIT 8"); err != nil {
		return nil, err
	}
	defer gamesByTC.Close()
	if gamesByResult, err = platform.Query(ctx, "SELECT result, COUNT(*) as cnt FROM games GROUP BY result"); err != nil {
		return nil, err
	}
	defer gamesByResult.Close()
	if regByDay, err = platform.Query(ctx, "SELECT DATE(to_timestamp(created_at/1000))::text as day, COUNT(*) as cnt FROM users WHERE created_at > extract(epoch from now()-interval '30 days')*1000 GROUP BY day ORDER BY day ASC"); err != nil {
		return nil, err
	}
	defer regByDay.Close()
	if gamesByDay, err = platform.Query(ctx, "SELECT DATE(to_timestamp(ended_at/1000))::text as day, COUNT(*) as cnt FROM games WHERE ended_at > extract(epoch from now()-interval '30 days')*1000 GROUP BY day ORDER BY day ASC"); err != nil {
		return nil, err
	}
	defer gamesByDay.Close()

	var mostWinsUser string
	var mostWinsVal int
	hasMostWins := platform.QueryRow(ctx, "SELECT username, wins FROM users ORDER BY wins DESC LIMIT 1").Scan(&mostWinsUser, &mostWinsVal) == nil

	var avgRaw sql.NullFloat64
	if err = platform.QueryRow(ctx, "SELECT AVG(jsonb_array_length(moves::jsonb)) as avg FROM games WHERE moves IS NOT NULL AND moves != '[]' AND moves != 'null'").Scan(&avgRaw); err != nil {
		return nil, err
	}

	// Удалённые аккаунты остаются в общем счётчике (routes/_shared.js).
	deletedUsers := 0
	_ = platform.QueryRow(ctx, "SELECT COUNT(*) FROM deleted_usernames").Scan(&deletedUsers)

	totalMessages := dm + chat + clubChat

	var mostWins any
	if hasMostWins {
		mostWins = map[string]any{"username": mostWinsUser, "wins": mostWinsVal}
	}

	founded := time.Date(2026, time.March, 30, 0, 0, 0, 0, time.UTC)
	daysAlive := int64(time.Since(founded).Hours() / 24) // Math.floor

	puzzleSuccessRate := 0
	if puzzleAttempts > 0 {
		x := float64(puzzleSolved) / float64(puzzleAttempts) * 100
		puzzleSuccessRate = int(x + 0.5) // Math.round
	}
	avgGameMoves := 0
	if avgRaw.Valid {
		avgGameMoves = int(avgRaw.Float64 + 0.5)
	}

	return map[string]any{
		"meta": map[string]any{"daysAlive": daysAlive, "founded": "30.03.2026"},
		"totals": map[string]any{
			"users": users + deletedUsers, "deletedUsers": deletedUsers, "games": games, "messages": totalMessages,
			"dmMessages": dm, "chatMessages": chat, "clubMessages": clubChat,
			"blogPosts": blogPosts, "blogComments": blogComments,
			"blogLikes": blogLikes, "blogViews": blogViews,
			"forums": forums, "forumReplies": forumReplies,
			"tournaments": tournaments, "clubs": clubsN,
			"puzzleAttempts": puzzleAttempts, "puzzleSolved": puzzleSolved,
		},
		"leaders": map[string]any{
			"rating":   collectKVRows(topRating, "username", "rating"),
			"puzzle":   collectKVRows(topPuzzle, "username", "puzzle_rating"),
			"games":    collectKVRows(topGames, "username", "games_played"),
			"mostWins": mostWins,
		},
		"charts": map[string]any{
			"gamesByTC":     collectKVRows(gamesByTC, "time_control", "cnt"),
			"gamesByResult": collectKVRows(gamesByResult, "result", "cnt"),
			"regByDay":      collectDayRows(regByDay),
			"gamesByDay":    collectDayRows(gamesByDay),
		},
		"misc": map[string]any{
			"avgGameMoves": avgGameMoves, "puzzleSuccessRate": puzzleSuccessRate,
		},
	}, nil
}

// collectKVRows — rows в JSON в виде {username, rating} и т.п. — ключи
// совпадают с именами колонок SQL (Node отдаёт rows как есть).
func collectKVRows(rows *sql.Rows, k1, k2 string) []map[string]any {
	out := []map[string]any{}
	for rows.Next() {
		var v1 string
		var v2 int64
		if err := rows.Scan(&v1, &v2); err != nil {
			break
		}
		out = append(out, map[string]any{k1: v1, k2: v2})
	}
	return out
}

// collectDayRows — день из DATE(...)::text ('2026-05-01') сериализуем как
// ISO-строку с нулевой меткой ('2026-05-01T00:00:00.000Z') — так её отдаёт
// Express для pg-даты при UTC-сервере.
func collectDayRows(rows *sql.Rows) []map[string]any {
	out := []map[string]any{}
	for rows.Next() {
		var day string
		var cnt int
		if err := rows.Scan(&day, &cnt); err != nil {
			break
		}
		out = append(out, map[string]any{"day": day + "T00:00:00.000Z", "cnt": cnt})
	}
	return out
}

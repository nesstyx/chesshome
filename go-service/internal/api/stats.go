// stats.go — GET /api/stats (порт routes/stats.js): 24 выборки за запрос,
// кэш 60 секунд, одновременные запросы делят одну пересборку.
package api

import (
	"context"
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
	// Собственный контекст без привязки к r.Context() первого клиента:
	// закрытие вкладки лидера отменяло пересборку для всех ожидающих.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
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

	// Каждый набор читается сразу и закрывается: раньше все 7 *sql.Rows
	// открывались до начала чтения и держали по соединению из пула.
	queryKV := func(q string) ([]map[string]any, error) {
		rows, err := platform.Query(ctx, q)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []map[string]any{}
		for rows.Next() {
			var k string
			var v int64
			if err := rows.Scan(&k, &v); err != nil {
				return nil, err
			}
			out = append(out, map[string]any{"k": k, "v": v})
		}
		return out, rows.Err()
	}
	topRating, err := queryKV("SELECT username, rating FROM users ORDER BY rating DESC LIMIT 5")
	if err != nil {
		return nil, err
	}
	topPuzzle, err := queryKV("SELECT username, puzzle_rating FROM users WHERE puzzle_attempted > 0 ORDER BY puzzle_rating DESC LIMIT 5")
	if err != nil {
		return nil, err
	}
	topGames, err := queryKV("SELECT username, games_played FROM users ORDER BY games_played DESC LIMIT 5")
	if err != nil {
		return nil, err
	}
	gamesByTC, err := queryKV("SELECT time_control, COUNT(*) as cnt FROM games WHERE time_control IS NOT NULL GROUP BY time_control ORDER BY cnt DESC LIMIT 8")
	if err != nil {
		return nil, err
	}
	gamesByResult, err := queryKV("SELECT result, COUNT(*) as cnt FROM games GROUP BY result")
	if err != nil {
		return nil, err
	}
	regByDay, err := queryKV("SELECT DATE(to_timestamp(created_at/1000))::text as day, COUNT(*) as cnt FROM users WHERE created_at > extract(epoch from now()-interval '30 days')*1000 GROUP BY day ORDER BY day ASC")
	if err != nil {
		return nil, err
	}
	gamesByDay, err := queryKV("SELECT DATE(to_timestamp(ended_at/1000))::text as day, COUNT(*) as cnt FROM games WHERE ended_at > extract(epoch from now()-interval '30 days')*1000 GROUP BY day ORDER BY day ASC")
	if err != nil {
		return nil, err
	}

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

	// Дата основания: самый старый аккаунт в БД, но не позже константы
	// 30.03.2026. Хардкод в будущем давал отрицательный daysAlive до этой
	// даты и «0» вечно после — а реальная дата легко берётся из users.
	founded := time.Date(2026, time.March, 30, 0, 0, 0, 0, time.UTC)
	var firstUser int64
	if err := platform.QueryRow(ctx, `SELECT COALESCE(MIN(created_at), 0) FROM users`).Scan(&firstUser); err == nil && firstUser > 0 {
		if t := time.UnixMilli(firstUser); t.Before(founded) {
			founded = t
		}
	}
	daysAlive := int64(time.Since(founded).Hours() / 24) // Math.floor
	if daysAlive < 0 {
		daysAlive = 0
	}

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
			"rating":   kvToRows(topRating, "username", "rating"),
			"puzzle":   kvToRows(topPuzzle, "username", "puzzle_rating"),
			"games":    kvToRows(topGames, "username", "games_played"),
			"mostWins": mostWins,
		},
		"charts": map[string]any{
			"gamesByTC":     kvToRows(gamesByTC, "time_control", "cnt"),
			"gamesByResult": kvToRows(gamesByResult, "result", "cnt"),
			"regByDay":      dayToRows(regByDay),
			"gamesByDay":    dayToRows(gamesByDay),
		},
		"misc": map[string]any{
			"avgGameMoves": avgGameMoves, "puzzleSuccessRate": puzzleSuccessRate,
		},
	}, nil
}

// kvToRows — []{k,v} в JSON вида {username, rating}: ключи совпадают с
// именами колонок SQL (Node отдаёт rows как есть).
func kvToRows(list []map[string]any, k1, k2 string) []map[string]any {
	out := []map[string]any{}
	for _, kv := range list {
		out = append(out, map[string]any{k1: kv["k"], k2: kv["v"]})
	}
	return out
}

// День из DATE(...)::text ('2026-05-01') сериализуем как ISO-строку с
// нулевой меткой — так её отдавал Express для pg-даты при UTC-сервере.
func dayToRows(list []map[string]any) []map[string]any {
	out := []map[string]any{}
	for _, kv := range list {
		day, _ := kv["k"].(string)
		out = append(out, map[string]any{"day": day + "T00:00:00.000Z", "cnt": kv["v"]})
	}
	return out
}


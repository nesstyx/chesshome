// broadcasts.go — порт server/routes/broadcasts.js (12 API-эндпоинтов).
// HTML-страницы /broadcasts* остаются в Node. PGN принимается от скрипта
// scripts/broadcast-pusher.js по ключу BROADCAST_PUSH_KEY (x-broadcast-key).
package api

import (
	"context"
	"database/sql"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"chesshome-go/internal/auth"
	"chesshome-go/internal/platform"
)

var broadcastRoundIDRe = regexp.MustCompile(`^[A-Za-z0-9]{4,16}$`)

// EnsureBroadcastSchema — те же CREATE TABLE IF NOT EXISTS, что в broadcasts.js.
// Возвращает ошибку: сервис не должен стартовать с отсутствующими таблицами.
func EnsureBroadcastSchema(ctx context.Context) error {
	var firstErr error
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS broadcast_tournaments (
		  id           TEXT PRIMARY KEY,
		  name         TEXT NOT NULL,
		  description  TEXT,
		  starts_at    BIGINT NOT NULL DEFAULT 0,
		  created_by   TEXT,
		  created_at   BIGINT NOT NULL,
		  updated_at   BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS broadcasts (
		  id            TEXT PRIMARY KEY,
		  name          TEXT NOT NULL,
		  description   TEXT,
		  starts_at     BIGINT NOT NULL DEFAULT 0,
		  round_id      TEXT,
		  source_url    TEXT,
		  tournament_id TEXT REFERENCES broadcast_tournaments(id) ON DELETE CASCADE,
		  created_by    TEXT,
		  created_at    BIGINT NOT NULL,
		  updated_at    BIGINT NOT NULL
		)`,
		`ALTER TABLE broadcasts
		 ADD COLUMN IF NOT EXISTS tournament_id
		 TEXT REFERENCES broadcast_tournaments(id) ON DELETE CASCADE`,
		`CREATE TABLE IF NOT EXISTS broadcast_pgn (
		  broadcast_id TEXT PRIMARY KEY REFERENCES broadcasts(id) ON DELETE CASCADE,
		  pgn          TEXT NOT NULL,
		  result       TEXT,
		  white        TEXT,
		  black        TEXT,
		  plies        INT NOT NULL DEFAULT 0,
		  updated_at   BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS broadcast_chat (
		  id           TEXT PRIMARY KEY,
		  broadcast_id TEXT NOT NULL REFERENCES broadcasts(id) ON DELETE CASCADE,
		  user_id      TEXT NOT NULL,
		  username     TEXT NOT NULL,
		  text         TEXT NOT NULL,
		  created_at   BIGINT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_broadcast_chat ON broadcast_chat (broadcast_id, created_at)`,
	} {
		if _, err := platform.Exec(ctx, ddl); err != nil {
			logErr("[Broadcasts] schema:", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// ── Хелперы ─────────────────────────────────────────────────────────

// extractRoundId — последний сегмент ссылки lichess broadcast.
func extractRoundID(input string) string {
	clean := strings.TrimRight(strings.Split(strings.Split(input, "#")[0], "?")[0], "/")
	seg := clean[strings.LastIndex(clean, "/")+1:]
	if broadcastRoundIDRe.MatchString(seg) {
		return seg
	}
	return ""
}

// pgnMeta — быстрые метаданные PGN без полного парсинга.
// Теговые regexp компилируются один раз (раньше — на каждый вызов pgnMeta).
var pgnTagCache sync.Map // name -> *regexp.Regexp

func pgnTagRe(name string) *regexp.Regexp {
	if re, ok := pgnTagCache.Load(name); ok {
		return re.(*regexp.Regexp)
	}
	re := regexp.MustCompile(`\[` + name + ` "([^"]*)"\]`)
	pgnTagCache.Store(name, re)
	return re
}

var pgnClkCountRe = regexp.MustCompile(`\[%clk`)
var pgnMovetextTokenRe = regexp.MustCompile(`^(\d+)\.*$`)
var pgnResultTokenRe = regexp.MustCompile(`^(1-0|0-1|1/2-1/2|\*)$`)

func pgnMeta(pgn string) (result, white, black string, plies int) {
	tag := func(name string) string {
		m := pgnTagRe(name).FindStringSubmatch(pgn)
		if m == nil {
			return ""
		}
		return m[1]
	}
	// F-90: полуходы считаем по токенам movetext (SAN); теги [%clk]
// НЕ обязательны для каждого хода и использовались ошибочно.
// clk остаётся fallback'ом для старых записей без movetext.
	plies = 0
	{
		movetext := pgnMovetextStrip.ReplaceAllString(pgn, " ")
		movetext = pgnCommentsStrip.ReplaceAllString(movetext, " ")
		for _, t := range strings.Fields(movetext) {
			if pgnMovetextTokenRe.MatchString(t) {
				continue
			}
			if pgnResultTokenRe.MatchString(t) {
				continue
			}
			plies++
		}
	}
	if plies == 0 {
		plies = len(pgnClkCountRe.FindAllString(pgn, -1))
	}
	if plies == 0 {
		movetext := pgnMovetextStrip.ReplaceAllString(pgn, " ")
		movetext = pgnCommentsStrip.ReplaceAllString(movetext, " ")
		for _, t := range strings.Fields(movetext) {
			if pgnMovetextTokenRe.MatchString(t) {
				continue
			}
			if pgnResultTokenRe.MatchString(t) {
				continue
			}
			plies++
		}
	}
	return tag("Result"), tag("White"), tag("Black"), plies
}

var (
	pgnMovetextStrip = regexp.MustCompile(`\[[^\]]*\]\s*`)
	pgnCommentsStrip = regexp.MustCompile(`\{[^}]*\}`)
)

// broadcastStatus — upcoming → live/paused → finished.
func broadcastStatus(pgnUpdatedAt *int64, startsAt int64, result string) string {
	ts := now().UnixMilli()
	if pgnUpdatedAt == nil {
		if startsAt > ts {
			return "upcoming"
		}
		return "pending"
	}
	if result != "" && result != "*" {
		return "finished"
	}
	if ts-*pgnUpdatedAt < 15*60*1000 {
		return "live"
	}
	return "paused"
}

const broadcastListSQL = `
  SELECT b.id, b.name, b.description, b.starts_at, b.round_id, b.source_url,
         b.tournament_id, t.name AS t_name,
         b.created_at, b.updated_at,
         p.pgn, p.result, p.white, p.black, COALESCE(p.plies, 0) AS plies, p.updated_at AS pgn_updated_at
  FROM broadcasts b
  LEFT JOIN broadcast_tournaments t ON t.id = b.tournament_id
  LEFT JOIN broadcast_pgn p ON p.broadcast_id = b.id
`

func scanBroadcast(rows *sql.Rows, withPgn bool) (map[string]any, error) {
	var id, name string
	var description, roundID, sourceURL, tournamentID, tName, pgn, result, white, black sql.NullString
	var startsAt, createdAt, updatedAt, plies int64
	var pgnUpdatedAt sql.NullInt64
	err := rows.Scan(&id, &name, &description, &startsAt, &roundID, &sourceURL, &tournamentID, &tName,
		&createdAt, &updatedAt, &pgn, &result, &white, &black, &plies, &pgnUpdatedAt)
	if err != nil {
		return nil, err
	}
	var pgnUpd *int64
	if pgnUpdatedAt.Valid {
		v := pgnUpdatedAt.Int64
		pgnUpd = &v
	}
	nullStr := func(n sql.NullString) any {
		if !n.Valid {
			return nil
		}
		return n.String
	}
	b := map[string]any{
		"id": id, "name": name,
		"description":    orEmpty(description.String),
		"startsAt":       startsAt,
		"roundId":        nullStr(roundID),
		"sourceUrl":      nullStr(sourceURL),
		"tournamentId":   nullStr(tournamentID),
		"tournamentName": nullStr(tName),
		"createdAt":      createdAt,
		"updatedAt":      updatedAt,
		"status":         broadcastStatus(pgnUpd, startsAt, result.String),
		"result":         nullStr(result),
		"white":          nullStr(white),
		"black":          nullStr(black),
		"plies":          plies,
	}
	if pgnUpd != nil {
		b["lastMoveAt"] = *pgnUpd
	} else {
		b["lastMoveAt"] = nil
	}
	if withPgn {
		b["pgn"] = pgn.String
	}
	return b, nil
}

func orEmpty(s string) string {
	if s == "" {
		return ""
	}
	return s
}

// tournamentStatus — статус группы партий.
func tournamentStatus(games []map[string]any, startsAt int64) string {
	if len(games) == 0 {
		if startsAt > now().UnixMilli() {
			return "upcoming"
		}
		return "pending"
	}
	has := func(st string) bool {
		for _, g := range games {
			if g["status"] == st {
				return true
			}
		}
		return false
	}
	all := func(st string) bool {
		for _, g := range games {
			if g["status"] != st {
				return false
			}
		}
		return true
	}
	if has("live") {
		return "live"
	}
	if all("finished") {
		return "finished"
	}
	if has("paused") {
		return "paused"
	}
	if has("upcoming") {
		return "upcoming"
	}
	return "pending"
}

// ── Регистрация ─────────────────────────────────────────────────────

func (s *API) registerBroadcasts(mux *http.ServeMux) {
	authMw := auth.AuthMiddleware(s.Cfg.JWTSecret)
	strict := platform.RateLimit(s.Limiter.Strict, "Слишком много запросов.")

	mux.HandleFunc("GET /api/broadcast-tournaments", s.handleBroadcastTournaments)
	mux.Handle("POST /api/broadcast-tournaments", authMw(http.HandlerFunc(s.adminWrap(s.handleBroadcastTournamentCreate))))
	mux.Handle("POST /api/broadcast-tournaments/{id}/delete", authMw(http.HandlerFunc(s.adminWrap(s.handleBroadcastTournamentDelete))))

	mux.HandleFunc("GET /api/broadcasts", s.handleBroadcastList)
	mux.Handle("POST /api/broadcasts/push", strict(http.HandlerFunc(s.handleBroadcastPush)))
	mux.HandleFunc("GET /api/broadcasts/{id}", s.handleBroadcastGet)
	mux.Handle("POST /api/broadcasts", authMw(http.HandlerFunc(s.adminWrap(s.handleBroadcastCreate))))
	mux.HandleFunc("GET /api/broadcasts/{id}/chat", s.handleBroadcastChatGet)
	mux.Handle("POST /api/broadcasts/{id}/chat",
		platform.RateLimit(s.Limiter.Strict, "Слишком много сообщений. Подождите немного.")(
			authMw(http.HandlerFunc(s.handleBroadcastChatPost))))
	mux.Handle("POST /api/broadcasts/{id}/chat/{mid}/delete", authMw(http.HandlerFunc(s.handleBroadcastChatDelete)))
	mux.Handle("POST /api/broadcasts/{id}/set-tournament", authMw(http.HandlerFunc(s.adminWrap(s.handleBroadcastSetTournament))))
	mux.Handle("POST /api/broadcasts/{id}/delete", authMw(http.HandlerFunc(s.adminWrap(s.handleBroadcastDelete))))
}

// adminWrap — аналог `await requireAdmin(req,res, async () => ...)`.
func (s *API) adminWrap(h func(http.ResponseWriter, *http.Request)) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := auth.RequireAdmin(w, r); !ok {
			return
		}
		h(w, r)
	}
}

// ── Список турниров трансляций со сводным статусом ──────────────────

func (s *API) handleBroadcastTournaments(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := dbCtx(r)
	defer cancel()
	rows, err := platform.Query(ctx, `
		SELECT t.id, t.name, t.description, t.starts_at, t.created_at, t.updated_at,
		       b.id AS b_id, b.starts_at AS b_starts_at, b.created_at AS b_created_at,
		       p.result, p.white, p.black, p.updated_at AS pgn_updated_at
		FROM broadcast_tournaments t
		LEFT JOIN broadcasts b ON b.tournament_id = t.id
		LEFT JOIN broadcast_pgn p ON p.broadcast_id = b.id
		ORDER BY t.starts_at DESC, t.created_at DESC, b.starts_at ASC`)
	if err != nil {
		logErr("[Broadcasts] tournaments list:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	defer rows.Close()
	type tRow struct {
		id, name, description          string
		startsAt, createdAt, updatedAt int64
		games                          []map[string]any
	}
	byID := map[string]*tRow{}
	var order []string

	for rows.Next() {
		var id, name string
		var description sql.NullString
		var startsAt, createdAt, updatedAt int64
		var bID sql.NullString
		var bStartsAt sql.NullInt64
		var bCreatedAt sql.NullInt64
		var result, white, black sql.NullString
		var pgnUpdatedAt sql.NullInt64

		if err := rows.Scan(&id, &name, &description, &startsAt, &createdAt, &updatedAt,
			&bID, &bStartsAt, &bCreatedAt, &result, &white, &black, &pgnUpdatedAt); err != nil {
			continue
		}

		t, ok := byID[id]
		if !ok {
			t = &tRow{id: id, name: name, description: description.String, startsAt: startsAt, createdAt: createdAt, updatedAt: updatedAt}
			byID[id] = t
			order = append(order, id)
		}
		if !bID.Valid {
			continue
		}
		var pgnUpd *int64
		if pgnUpdatedAt.Valid {
			v := pgnUpdatedAt.Int64
			pgnUpd = &v
		}
		st := broadcastStatus(pgnUpd, bStartsAt.Int64, result.String)
		game := map[string]any{
			"status": st,
			"white":  nullOrNull(white),
			"black":  nullOrNull(black),
			"result": nullOrNull(result),
		}
		if pgnUpd != nil {
			game["pgnUpdatedAt"] = *pgnUpd
		} else {
			game["pgnUpdatedAt"] = nil
		}
		t.games = append(t.games, game)
	}
	rows.Close()

	out := []map[string]any{}
	for _, id := range order {
		t := byID[id]
		g := t.games
		withPlayers := map[string]any(nil)
		var bestUpd int64 = -1
		for _, x := range g {
			if x["white"] == nil && x["black"] == nil {
				continue
			}
			upd := int64(0)
			if v, ok := x["pgnUpdatedAt"].(int64); ok {
				upd = v
			}
			if upd > bestUpd {
				bestUpd = upd
				withPlayers = map[string]any{"white": x["white"], "black": x["black"]}
			}
		}
		var lastMoveAt any
		var maxUpd int64
		for _, x := range g {
			if v, ok := x["pgnUpdatedAt"].(int64); ok && v > maxUpd {
				maxUpd = v
			}
		}
		if maxUpd > 0 {
			lastMoveAt = maxUpd
		}
		liveCount, finishedCount := 0, 0
		for _, x := range g {
			if x["status"] == "live" || x["status"] == "paused" {
				liveCount++
			}
			if x["status"] == "finished" {
				finishedCount++
			}
		}
		var players any
		if withPlayers != nil {
			players = withPlayers
		}
		out = append(out, map[string]any{
			"id": t.id, "name": t.name, "description": t.description,
			"startsAt": t.startsAt, "createdAt": t.createdAt, "updatedAt": t.updatedAt,
			"status":        tournamentStatus(g, t.startsAt),
			"gamesCount":    len(g),
			"liveCount":     liveCount,
			"finishedCount": finishedCount,
			"players":       players,
			"lastMoveAt":    lastMoveAt,
		})
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, out)
}

func nullOrNull(n sql.NullString) any {
	if !n.Valid {
		return nil
	}
	return n.String
}

// parseStartsAt — Number(startsAt) либо Date.parse строки.
func parseStartsAt(v any) (int64, bool) {
	if v == nil {
		return 0, false
	}
	if f, ok := v.(float64); ok {
		if f < 0 || f != f {
			return 0, false
		}
		return int64(f), true
	}
	if str, ok := v.(string); ok {
		if t, ok2 := parseDateJS(str); ok2 {
			return t, true
		}
		return 0, false
	}
	return 0, false
}

// parseDateJS — Date.parse для распространённых форматов.
func parseDateJS(s string) (int64, bool) {
	layouts := []string{
		time.RFC3339Nano, time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t.UnixMilli(), true
		}
	}
	return 0, false
}

// ── Создание/удаление турниров трансляций (только админ) ────────────

func (s *API) handleBroadcastTournamentCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name        any `json:"name"`
		StartsAt    any `json:"startsAt"`
		Description any `json:"description"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	name, _ := body.Name.(string)
	nameClean := strings.TrimSpace(name)
	if nameClean == "" || len([]rune(nameClean)) > 120 {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Название обязательно (до 120 символов)"})
		return
	}
	starts, ok := parseStartsAt(body.StartsAt)
	if !ok {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Некорректное время начала"})
		return
	}
	descClean := ""
	if s, ok := body.Description.(string); ok {
		descClean = truncateRunes(strings.TrimSpace(s), 500)
	} else {
		descClean = ""
	}
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()
	id := uuid.NewString()
	ts := now().UnixMilli()
	if _, err := platform.Exec(ctx, `
		INSERT INTO broadcast_tournaments (id, name, description, starts_at, created_by, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $6)`,
		id, nameClean, descClean, starts, claims.Username, ts); err != nil {
		logErr("[Broadcasts] tournament create:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *API) handleBroadcastTournamentDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := dbCtx(r)
	defer cancel()
	res, err := platform.Exec(ctx, `DELETE FROM broadcast_tournaments WHERE id = $1 RETURNING id`, id)
	if err != nil {
		logErr("[Broadcasts] tournament delete:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Турнир не найден"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ── Список трансляций ───────────────────────────────────────────────

func (s *API) handleBroadcastList(w http.ResponseWriter, r *http.Request) {
	tID := r.URL.Query().Get("tournament")
	ctx, cancel := dbCtx(r)
	defer cancel()
	var rows *sql.Rows
	var err error
	if tID != "" {
		rows, err = platform.Query(ctx, broadcastListSQL+" WHERE b.tournament_id = $1 ORDER BY b.starts_at ASC, b.created_at ASC LIMIT 200", tID)
	} else {
		rows, err = platform.Query(ctx, broadcastListSQL+" ORDER BY b.starts_at DESC, b.created_at DESC LIMIT 200")
	}
	if err != nil {
		logErr("[Broadcasts] list:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		b, err := scanBroadcast(rows, false)
		if err != nil {
			// Ошибка скана не замалчивается: пустой список маскировал сбой БД.
			logErr("[Broadcasts] scan:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка загрузки трансляций"})
			return
		}
		out = append(out, b)
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, out)
}

// ── Приём PGN от скрипта на ПК ──────────────────────────────────────

func (s *API) handleBroadcastPush(w http.ResponseWriter, r *http.Request) {
	// 1) rate limit уже применён маршрутом; 2) ключ скрипта.
	key := s.Cfg.BroadcastPushKey
	if key == "" {
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "BROADCAST_PUSH_KEY не настроен на сервере"})
		return
	}
	if !platform.SafeSecretEqual(r.Header.Get("x-broadcast-key"), key) {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Неверный ключ"})
		return
	}
	var body struct {
		RoundID string `json:"roundId"`
		PGN     string `json:"pgn"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	if !broadcastRoundIDRe.MatchString(body.RoundID) {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Некорректный roundId"})
		return
	}
	if !strings.Contains(body.PGN, "[Event") || len(body.PGN) > 1536*1024 { // 1.5 * 1024 * 1024
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Некорректный PGN"})
		return
	}
	ctx, cancel := dbCtx(r)
	defer cancel()

	rows, err := platform.Query(ctx, `SELECT id FROM broadcasts WHERE round_id = $1`, body.RoundID)
	if err != nil {
		logErr("[Broadcasts] push:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if len(ids) == 0 {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Нет трансляции с таким roundId (создайте её в админке)"})
		return
	}
	result, white, black, plies := pgnMeta(body.PGN)
	ts := now().UnixMilli()
	for _, id := range ids {
		if _, err := platform.Exec(ctx, `
			INSERT INTO broadcast_pgn (broadcast_id, pgn, result, white, black, plies, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (broadcast_id) DO UPDATE SET
			  pgn = EXCLUDED.pgn, result = EXCLUDED.result, white = EXCLUDED.white,
			  black = EXCLUDED.black, plies = EXCLUDED.plies, updated_at = EXCLUDED.updated_at`,
			id, body.PGN, result, white, black, plies, ts); err != nil {
			logErr("[Broadcasts] push update:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
			return
		}
		_, _ = platform.Exec(ctx, `UPDATE broadcasts SET updated_at = $1 WHERE id = $2`, ts, id)
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "updated": len(ids), "plies": plies})
}

// ── Одна трансляция (детали + PGN для поллинга) ─────────────────────

func (s *API) handleBroadcastGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := dbCtx(r)
	defer cancel()
	rows, err := platform.Query(ctx, broadcastListSQL+" WHERE b.id = $1", id)
	if err != nil {
		logErr("[Broadcasts] get:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	defer rows.Close()
	if !rows.Next() {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Трансляция не найдена"})
		return
	}
	b, err := scanBroadcast(rows, true)
	if err != nil {
		logErr("[Broadcasts] scan:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, b)
}

// ── Создание трансляции (только админ) ──────────────────────────────

func (s *API) handleBroadcastCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name         any    `json:"name"`
		StartsAt     any    `json:"startsAt"`
		RoundID      string `json:"roundId"`
		SourceURL    string `json:"sourceUrl"`
		Description  any    `json:"description"`
		TournamentID any    `json:"tournamentId"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	name, _ := body.Name.(string)
	nameClean := strings.TrimSpace(name)
	if nameClean == "" || len([]rune(nameClean)) > 120 {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Название обязательно (до 120 символов)"})
		return
	}
	starts, ok := parseStartsAt(body.StartsAt)
	if !ok {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Некорректное время начала"})
		return
	}
	roundClean := ""
	if broadcastRoundIDRe.MatchString(body.RoundID) {
		roundClean = body.RoundID
	} else {
		roundClean = extractRoundID(body.SourceURL)
	}
	// Схема ссылки строго http(s): javascript: в sourceUrl исполнялся на
	// странице трансляции при клике по «Источнику» (stored XSS).
	urlClean := ""
	if raw := strings.TrimSpace(body.SourceURL); raw != "" {
		if !strings.HasPrefix(raw, "https://") && !strings.HasPrefix(raw, "http://") {
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Некорректная ссылка на источник"})
			return
		}
		urlClean = truncateRunes(raw, 300)
	}
	descClean := ""
	if s2, ok := body.Description.(string); ok {
		descClean = truncateRunes(strings.TrimSpace(s2), 500)
	}

	ctx, cancel := dbCtx(r)
	defer cancel()
	// NULL вместо "": пустая строка в tournament_id ломала INSERT внешним
	// ключом — создать трансляцию без турнира было невозможно (500).
	var tourClean any = nil
	if body.TournamentID != nil {
		tid, _ := body.TournamentID.(string)
		if tid != "" {
			var one string
			if platform.QueryRow(ctx, `SELECT id FROM broadcast_tournaments WHERE id = $1`, tid).Scan(&one) != nil {
				platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Турнир не найден"})
				return
			}
			tourClean = tid
		}
	}
	claims := auth.UserFromCtx(r)
	id := uuid.NewString()
	ts := now().UnixMilli()
	if _, err := platform.Exec(ctx, `
		INSERT INTO broadcasts (id, name, description, starts_at, round_id, source_url, tournament_id, created_by, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9)`,
		id, nameClean, descClean, starts, roundClean, urlClean, tourClean, claims.Username, ts); err != nil {
		logErr("[Broadcasts] create:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

// ── Чат трансляции ──────────────────────────────────────────────────

func (s *API) handleBroadcastChatGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	after := parseIntQuery(r.URL.Query().Get("after"))
	ctx, cancel := dbCtx(r)
	defer cancel()
	var rows *sql.Rows
	var err error
	if after != 0 {
		rows, err = platform.Query(ctx, `
			SELECT id, user_id, username, text, created_at FROM broadcast_chat
			WHERE broadcast_id = $1 AND created_at > $2
			ORDER BY created_at ASC LIMIT 100`, id, after)
	} else {
		rows, err = platform.Query(ctx, `
			SELECT id, user_id, username, text, created_at FROM (
			  SELECT id, user_id, username, text, created_at FROM broadcast_chat
			  WHERE broadcast_id = $1 ORDER BY created_at DESC LIMIT 100
			) t ORDER BY created_at ASC`, id)
	}
	if err != nil {
		logErr("[Broadcasts] chat get:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	defer rows.Close()
	messages := []map[string]any{}
	for rows.Next() {
		var mid, userID, username, text string
		var createdAt int64
		if rows.Scan(&mid, &userID, &username, &text, &createdAt) == nil {
			messages = append(messages, map[string]any{
				"id": mid, "userId": userID, "username": username, "text": text, "createdAt": createdAt,
			})
		}
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, map[string]any{"messages": messages})
}

func (s *API) handleBroadcastChatPost(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Text string `json:"text"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	text := strings.TrimSpace(body.Text)
	if text == "" || len([]rune(text)) > 300 {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Сообщение пустое или длиннее 300 символов"})
		return
	}
	ctx, cancel := dbCtx(r)
	defer cancel()
	var one string
	if platform.QueryRow(ctx, `SELECT id FROM broadcasts WHERE id = $1`, id).Scan(&one) != nil {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Трансляция не найдена"})
		return
	}
	claims := auth.UserFromCtx(r)
	username := claims.Username
	if username == "" {
		username = "user"
	}
	mid := uuid.NewString()
	ts := now().UnixMilli()
	// Единые правила с остальными каналами: автомод-запись и скрытие
	// сообщений тенево-забаненных (broadcast-чат их обходил).
	s.Bridge.AutomodRecord(bridgeEvent(username, "broadcast", text))
	if u, err := auth.GetUser(ctx, auth.Lower(username)); err == nil && u != nil && u.ShadowBanned {
		_, _ = platform.Exec(ctx, `
			INSERT INTO broadcast_chat (id, broadcast_id, user_id, username, text, created_at)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			mid, id, username, username, text, ts)
		platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "id": mid})
		return
	}
	if _, err := platform.Exec(ctx, `
		INSERT INTO broadcast_chat (id, broadcast_id, user_id, username, text, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		mid, id, username, username, text, ts); err != nil {
		logErr("[Broadcasts] chat post:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "id": mid})
}

func (s *API) handleBroadcastChatDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	mid := r.PathValue("mid")
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()

	var userID string
	err := platform.QueryRow(ctx,
		`SELECT user_id FROM broadcast_chat WHERE id = $1 AND broadcast_id = $2`, mid, id).Scan(&userID)
	if err == sql.ErrNoRows {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Сообщение не найдено"})
		return
	}
	if err != nil {
		logErr("[Broadcasts] chat delete:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	if userID != claims.Username {
		// Не автор — только админ сайта.
		if _, ok := auth.RequireAdmin(w, r); !ok {
			return
		}
	}
	if _, err := platform.Exec(ctx, `DELETE FROM broadcast_chat WHERE id = $1`, mid); err != nil {
		logErr("[Broadcasts] chat delete:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ── Привязка партии к турниру (только админ) ────────────────────────

func (s *API) handleBroadcastSetTournament(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		TournamentID any `json:"tournamentId"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	ctx, cancel := dbCtx(r)
	defer cancel()
	var one string
	if platform.QueryRow(ctx, `SELECT id FROM broadcasts WHERE id = $1`, id).Scan(&one) != nil {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Трансляция не найдена"})
		return
	}
	if body.TournamentID == nil {
		if _, err := platform.Exec(ctx, `UPDATE broadcasts SET tournament_id = NULL, updated_at = $1 WHERE id = $2`, now().UnixMilli(), id); err != nil {
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
			return
		}
		platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "tournamentId": nil})
		return
	}
	tid, _ := body.TournamentID.(string)
	if tid == "" {
		// '' тоже отвязывает (tournamentId == '' в JS-проверке).
		if _, err := platform.Exec(ctx, `UPDATE broadcasts SET tournament_id = NULL, updated_at = $1 WHERE id = $2`, now().UnixMilli(), id); err != nil {
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
			return
		}
		platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "tournamentId": nil})
		return
	}
	var tOne string
	if platform.QueryRow(ctx, `SELECT id FROM broadcast_tournaments WHERE id = $1`, tid).Scan(&tOne) != nil {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Турнир не найден"})
		return
	}
	if _, err := platform.Exec(ctx, `UPDATE broadcasts SET tournament_id = $1, updated_at = $2 WHERE id = $3`, tid, now().UnixMilli(), id); err != nil {
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "tournamentId": tid})
}

// ── Удаление трансляции (только админ) ──────────────────────────────

func (s *API) handleBroadcastDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := dbCtx(r)
	defer cancel()
	res, err := platform.Exec(ctx, `DELETE FROM broadcasts WHERE id = $1 RETURNING id`, id)
	if err != nil {
		logErr("[Broadcasts] delete:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка сервера"})
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Трансляция не найдена"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

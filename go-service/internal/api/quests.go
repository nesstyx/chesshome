// quests.go — порт server/routes/quests.js (3 эндпоинта, Сезон 2).
package api

import (
	"chesshome-go/internal/auth"
	"chesshome-go/internal/platform"
	"chesshome-go/internal/shared"
	"database/sql"
	"net/http"
	"strconv"
)

func (s *API) registerQuests(mux *http.ServeMux) {
	mux.Handle("GET /api/quests/list", s.AuthMiddlewareWrap(http.HandlerFunc(s.handleQuestsList)))
	mux.Handle("POST /api/quests/complete", s.AuthMiddlewareWrap(http.HandlerFunc(s.handleQuestsComplete)))
	mux.HandleFunc("GET /api/quests/leaderboard", s.handleQuestsLeaderboard)
}

func (s *API) seasonDay() int64 {
	return shared.SeasonDay(now(), s.Cfg.SeasonStart)
}

func (s *API) handleQuestsList(w http.ResponseWriter, r *http.Request) {
	claims := auth.UserFromCtx(r)
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit < 1 {
		limit = 20
	}
	if limit > 20 {
		limit = 20
	}
	offset := (page - 1) * limit
	currentDay := s.seasonDay()

	ctx, cancel := dbCtx(r)
	defer cancel()

	rows, err := platform.Query(ctx, `
                SELECT q.id, q.day, q.title, q.reward_crystals, q.is_mega, q.type,
                       CASE WHEN uq.quest_id IS NOT NULL THEN true ELSE false END as completed,
                       CASE WHEN q.day <= $1 THEN true ELSE false END as unlocked_by_date
                FROM quests q
                LEFT JOIN user_quests uq ON q.id = uq.quest_id AND uq.user_id = $2
                ORDER BY q.day
                LIMIT $3 OFFSET $4
        `, currentDay, claims.UserID, limit, offset)
	if err != nil {
		logErr("[Quests list]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка загрузки квестов"})
		return
	}
	type questRow struct {
		ID             string
		Day            int
		Title          string
		RewardCrystals int
		IsMega         bool
		Type           string
		Completed      bool
		UnlockedByDate bool
	}
	quests := []map[string]any{}
	for rows.Next() {
		var q questRow
		if err := rows.Scan(&q.ID, &q.Day, &q.Title, &q.RewardCrystals, &q.IsMega, &q.Type, &q.Completed, &q.UnlockedByDate); err != nil {
			rows.Close()
			logErr("[Quests list] scan:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка загрузки квестов"})
			return
		}
		quests = append(quests, map[string]any{
			"id": q.ID, "day": q.Day, "title": q.Title,
			"reward_crystals": q.RewardCrystals, "is_mega": q.IsMega, "type": q.Type,
			"completed": q.Completed, "unlocked_by_date": q.UnlockedByDate,
		})
	}
	rows.Close()

	var total int
	if err := platform.QueryRow(ctx, `SELECT COUNT(*) as total FROM quests`).Scan(&total); err != nil {
		logErr("[Quests list] count:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка загрузки квестов"})
		return
	}

	var totalCrystals int64
	var lastUpdated sql.NullInt64
	if err := platform.QueryRow(ctx,
		`SELECT total_crystals, total_crystals_updated_at FROM users WHERE id = $1`, claims.UserID).
		Scan(&totalCrystals, &lastUpdated); err != nil && err != sql.ErrNoRows {
		logErr("[Quests list] stats:", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка загрузки квестов"})
		return
	}
	// todayStart — полночь по серверному времени (new Date().setHours(0,0,0,0)).
	todayStart := shared.LocalMidnight(now())
	canDoToday := !lastUpdated.Valid || lastUpdated.Int64 < todayStart

	var availableQuestID any
	var firstID string
	err = platform.QueryRow(ctx, `
                SELECT q.id
                FROM quests q
                WHERE q.day <= $1
                  AND NOT EXISTS (SELECT 1 FROM user_quests uq WHERE uq.quest_id = q.id AND uq.user_id = $2)
                ORDER BY q.day
                LIMIT 1
        `, currentDay, claims.UserID).Scan(&firstID)
	if err == nil {
		availableQuestID = firstID
	}

	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"quests":           quests,
		"pagination":       map[string]any{"page": page, "limit": limit, "total": total},
		"currentDay":       currentDay,
		"canDoToday":       canDoToday,
		"availableQuestId": availableQuestID,
		"totalCrystals":    totalCrystals,
	})
}

func (s *API) handleQuestsComplete(w http.ResponseWriter, r *http.Request) {
	claims := auth.UserFromCtx(r)
	// per-user лимит 5/мин (limiterQuests.check(userId)).
	if res := s.Limiter.Quests.Check(claims.UserID); !res.Allowed {
		platform.WriteJSON(w, http.StatusTooManyRequests, map[string]any{"error": "Слишком много попыток. Подождите немного."})
		return
	}

	var body struct {
		Confirmed bool `json:"confirmed"`
	}
	_ = platform.DecodeBody(w, r, &body)
	confirmed := body.Confirmed

	currentDay := s.seasonDay()
	ts := now().UnixMilli()
	todayStart := shared.LocalMidnight(now())

	ctx, cancel := dbCtx(r)
	defer cancel()

	type questResult struct {
		payload map[string]any
		status  int
		errText string
	}
	var result questResult

	txErr := platform.WithTransaction(ctx, func(tx *sql.Tx) error {
		// FOR UPDATE — блокируем строку пользователя до конца транзакции.
		var lastUpdated sql.NullInt64
		err := tx.QueryRowContext(ctx,
			`SELECT total_crystals_updated_at FROM users WHERE id = $1 FOR UPDATE`, claims.UserID).Scan(&lastUpdated)
		if err == sql.ErrNoRows {
			result = questResult{errText: "Нет доступных квестов", status: 400}
			return nil
		}
		if err != nil {
			return err
		}
		li := int64(0)
		if lastUpdated.Valid {
			li = lastUpdated.Int64
		}
		if li >= todayStart {
			result = questResult{errText: "Сегодня вы уже выполнили квест", status: 400}
			return nil
		}

		var qid, qtype string
		var reward int
		err = tx.QueryRowContext(ctx, `
                        SELECT q.id, q.type, q.reward_crystals
                        FROM quests q
                        LEFT JOIN user_quests uq ON q.id = uq.quest_id AND uq.user_id = $1
                        WHERE q.day <= $2
                          AND uq.quest_id IS NULL
                          AND q.type IN ('manual', 'confirm')
                        ORDER BY q.day
                        LIMIT 1
                `, claims.UserID, currentDay).Scan(&qid, &qtype, &reward)
		if err == sql.ErrNoRows {
			result = questResult{errText: "Нет доступных квестов", status: 400}
			return nil
		}
		if err != nil {
			return err
		}

		if qtype == "confirm" && !confirmed {
			result = questResult{errText: "Нужно подтверждение", status: 400}
			return nil
		}

		// ON CONFLICT — вторая защита от гонки.
		var insertedID string
		err = tx.QueryRowContext(ctx, `
                        INSERT INTO user_quests (user_id, quest_id, completed_at, progress, target)
                        VALUES ($1, $2, $3, 0, 0)
                        ON CONFLICT (user_id, quest_id) DO NOTHING
                        RETURNING quest_id
                `, claims.UserID, qid, ts).Scan(&insertedID)
		if err == sql.ErrNoRows {
			result = questResult{errText: "Квест уже выполнен", status: 400}
			return nil
		}
		if err != nil {
			return err
		}

		var totalCrystals int64
		if err := tx.QueryRowContext(ctx, `
                        UPDATE users SET total_crystals = total_crystals + $1, total_crystals_updated_at = $2
                        WHERE id = $3 RETURNING total_crystals
                `, reward, ts, claims.UserID).Scan(&totalCrystals); err != nil {
			return err
		}

		result = questResult{payload: map[string]any{
			"success":          true,
			"added":            reward,
			"totalCrystals":    totalCrystals,
			"canDoToday":       false,
			"completedQuestId": qid,
		}}
		return nil
	})

	if txErr != nil {
		logErr("[Quests complete]", txErr)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка при выполнении квеста"})
		return
	}
	if result.errText != "" {
		platform.WriteJSON(w, result.status, map[string]any{"error": result.errText})
		return
	}
	platform.WriteJSON(w, http.StatusOK, result.payload)
}

func (s *API) handleQuestsLeaderboard(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit < 1 {
		limit = 10
	}
	if limit > 50 {
		limit = 50
	}
	ctx, cancel := dbCtx(r)
	defer cancel()
	rows, err := platform.Query(ctx, `
                SELECT username, total_crystals, total_crystals_updated_at
                FROM users
                WHERE total_crystals > 0
                ORDER BY total_crystals DESC, total_crystals_updated_at ASC
                LIMIT $1
        `, limit)
	if err != nil {
		logErr("[Quests leaderboard]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка загрузки лидерборда"})
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var username string
		var crystals int64
		var updatedAt sql.NullInt64
		if err := rows.Scan(&username, &crystals, &updatedAt); err != nil {
			logErr("[Quests leaderboard] scan:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка загрузки лидерборда"})
			return
		}
		var upd any
		if updatedAt.Valid {
			upd = updatedAt.Int64
		}
		out = append(out, map[string]any{"username": username, "total_crystals": crystals, "total_crystals_updated_at": upd})
	}
	platform.WriteJSON(w, http.StatusOK, out)
}

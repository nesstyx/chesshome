// follow.go — порт server/routes/follow.js (8 эндпоинтов).
package api

import (
	"net/http"

	"chesshome-go/internal/auth"
	"chesshome-go/internal/platform"
)

func (s *API) registerFollow(mux *http.ServeMux) {
	mux.Handle("POST /api/follow/{username}", s.AuthMiddlewareWrap(http.HandlerFunc(s.handleFollow)))
	mux.Handle("DELETE /api/follow/{username}", s.AuthMiddlewareWrap(http.HandlerFunc(s.handleUnfollow)))
	mux.Handle("POST /api/follow/{username}/unfollow", s.AuthMiddlewareWrap(http.HandlerFunc(s.handleUnfollow)))
	mux.Handle("GET /api/follow/check/{username}", s.AuthMiddlewareWrap(http.HandlerFunc(s.handleFollowCheck)))
	mux.HandleFunc("GET /api/follow/counts/{username}", s.handleFollowCounts)
	mux.HandleFunc("GET /api/follow/followers/{username}", s.handleFollowers)
	mux.HandleFunc("GET /api/follow/following/{username}", s.handleFollowing)
	mux.Handle("GET /api/follow/online-friends", s.AuthMiddlewareWrap(http.HandlerFunc(s.handleOnlineFriends)))
}

func (s *API) handleFollow(w http.ResponseWriter, r *http.Request) {
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()
	target, err := auth.GetUser(ctx, auth.Lower(r.PathValue("username")))
	if err != nil || target == nil {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Пользователь не найден"})
		return
	}
	follower := claims.Username
	following := target.Username // канонический регистр ника из БД
	if auth.Lower(follower) == auth.Lower(following) {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Нельзя подписаться на себя"})
		return
	}
	if _, err := platform.Exec(ctx,
		`INSERT INTO follows (follower, following, created_at) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
		follower, following, now().UnixMilli()); err != nil {
		logErr("[Follow]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка подписки"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *API) handleUnfollow(w http.ResponseWriter, r *http.Request) {
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()
	target, _ := auth.GetUser(ctx, auth.Lower(r.PathValue("username")))
	follower := claims.Username
	following := r.PathValue("username")
	if target != nil {
		following = target.Username
	}
	if _, err := platform.Exec(ctx, `DELETE FROM follows WHERE follower = $1 AND following = $2`, follower, following); err != nil {
		logErr("[Unfollow]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка отписки"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *API) handleFollowCheck(w http.ResponseWriter, r *http.Request) {
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()
	target, _ := auth.GetUser(ctx, auth.Lower(r.PathValue("username")))
	follower := claims.Username
	following := r.PathValue("username")
	if target != nil {
		following = target.Username
	}
	rows, err := platform.Query(ctx, `SELECT 1 FROM follows WHERE follower = $1 AND following = $2`, follower, following)
	if err != nil {
		logErr("[FollowCheck]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка проверки подписки"})
		return
	}
	followingFlag := false
	for rows.Next() {
		followingFlag = true
	}
	rows.Close()
	platform.WriteJSON(w, http.StatusOK, map[string]any{"following": followingFlag})
}

func (s *API) handleFollowCounts(w http.ResponseWriter, r *http.Request) {
	username := r.PathValue("username")
	ctx, cancel := dbCtx(r)
	defer cancel()
	// Резолвим канонический ник: follows хранит исходный регистр, запрос
	// с другим регистром возвращал нули.
	target, _ := auth.GetUser(ctx, auth.Lower(username))
	canonical := username
	if target != nil {
		canonical = target.Username
	}
	// Считаем только существующих пользователей — ровно тех, кто попадёт в список.
	count := func(column, filterColumn string) (n int, err error) {
		names, err := followNames(r, column, filterColumn, canonical)
		if err != nil {
			return 0, err
		}
		err = platform.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE username_low = ANY($1::text[])`, names).Scan(&n)
		return n, err
	}
	followers, err := count("follower", "following")
	var following int
	if err == nil {
		following, err = count("following", "follower")
	}
	if err != nil {
		logErr("[FollowCounts]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"followers": followers, "following": following})
}

// followNames — ники из follows в нижнем регистре (как users.username_low).
// Используется и счётчиком, и списком, чтобы они не расходились.
func followNames(r *http.Request, column, filterColumn, canonical string) ([]string, error) {
	ctx, cancel := dbCtx(r)
	defer cancel()
	rows, err := platform.Query(ctx,
		`SELECT `+column+` FROM follows WHERE `+filterColumn+` = $1 ORDER BY created_at DESC LIMIT 5000`, canonical)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, auth.Lower(name))
	}
	return names, rows.Err()
}

// followers/following — списки с online-флагом (presence-мост).
func (s *API) followList(w http.ResponseWriter, r *http.Request, column, filterColumn string) {
	username := r.PathValue("username")
	ctx, cancel := dbCtx(r)
	defer cancel()
	// Канонический ник + LIMIT: без него список не ограничивался и на каждого
	// подписчика шёл отдельный запрос пользователя (N+1).
	target, _ := auth.GetUser(ctx, auth.Lower(username))
	canonical := username
	if target != nil {
		canonical = target.Username
	}
	names, err := followNames(r, column, filterColumn, canonical)
	if err != nil {
		logErr("[FollowList]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	out := []map[string]any{}
	if len(names) > 0 {
		urows, err := platform.Query(ctx, `
			SELECT username, rating FROM users
			WHERE username_low = ANY($1::text[])`, names)
		if err != nil {
			logErr("[FollowList] users:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
		for urows.Next() {
			var uname string
			var rating int
			if err := urows.Scan(&uname, &rating); err != nil {
				continue
			}
			out = append(out, map[string]any{
				"username": uname,
				"online":   s.Bridge.IsOnline(uname),
				"rating":   rating,
			})
		}
		urows.Close()
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, out)
}

func (s *API) handleFollowers(w http.ResponseWriter, r *http.Request) {
	s.followList(w, r, "follower", "following")
}

func (s *API) handleFollowing(w http.ResponseWriter, r *http.Request) {
	s.followList(w, r, "following", "follower")
}

func (s *API) handleOnlineFriends(w http.ResponseWriter, r *http.Request) {
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()
	rows, err := platform.Query(ctx, `SELECT following FROM follows WHERE follower = $1`, claims.Username)
	if err != nil {
		logErr("[OnlineFriends]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			continue
		}
		u, err := auth.GetUser(ctx, auth.Lower(name))
		if err == nil && u != nil && s.Bridge.IsOnline(u.Username) {
			out = append(out, map[string]any{"username": u.Username, "rating": u.Rating})
		}
	}
	platform.WriteJSON(w, http.StatusOK, out)
}

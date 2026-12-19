// users.go — порт server/routes/users.js и /api/users/search из routes/auth.js.
package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"

	"chesshome-go/internal/auth"
	"chesshome-go/internal/platform"
	"chesshome-go/internal/shared"
)

// PROFILE_EMOJIS — белый список из server/validation/profile-emojis.js.
var profileEmojis = map[string]bool{}

func init() {
	emojis := []string{
		"😀", "😃", "😄", "😁", "😆", "😅", "😂", "🤣", "😊", "😇", "🙂", "🙃", "😉", "😌", "😍", "🥰",
		"😘", "😗", "😙", "😚", "😋", "😛", "😝", "😜", "🤪", "🤨", "🧐", "🤓", "😎", "🤩", "🥳", "😏",
		"😒", "😞", "😔", "😟", "😕", "🙁", "☹️", "😣", "😖", "😫", "😩", "🥺", "😢", "😭", "😤", "😠",
		"😡", "🤬", "🤯", "😳", "🥵", "🥶", "😱", "😨", "😰", "😥", "😓", "🤗", "🤔", "🤭", "🤫", "🤥",
		"😶", "😐", "😑", "😬", "🙄", "😯", "😦", "😧", "😮", "😲", "🥱", "😴", "🤤", "😪", "😵", "🤐",
		"🥴", "🤢", "🤮", "🤧", "😷", "🤒", "🤕", "🤑", "🤠", "😈", "👿", "👹", "👺", "💩", "👻", "💀",
		"☠️", "👽", "🤖", "🎃", "😺", "😸", "😹", "😻", "😼", "😽", "🙀", "😿", "😾", "🙈", "🙉", "🙊",
		"🐶", "🐱", "🐭", "🐹", "🐰", "🦊", "🐻", "🐼", "🐨", "🐯", "🦁", "🐮", "🐷", "🐸", "🐒", "🐔",
		"🐧", "🐦", "🐤", "🐣", "🐥", "🐺", "🐗", "🐴", "🦄", "🐝", "🐛", "🦋", "🐌", "🐞", "🐜", "🦟",
		"🦗", "🕷️", "🦂", "🐢", "🐍", "🦎", "🐙", "🦑", "🦐", "🦞", "🐠", "🐟", "🐡", "🐬", "🐳", "🐋",
		"🦈", "🐊", "🐅", "🐆", "🦓", "🦍", "🦧", "🦣", "🐘", "🦛", "🦏", "🐪", "🐫", "🦒", "🦘", "🐃",
		"🐂", "🐄", "🐎", "🐖", "🐏", "🐑", "🦙", "🐐", "🦌", "🐕", "🐩", "🐈", "🐓", "🦃", "🐇", "🐁",
		"🐀", "🐿️", "🦔", "🐾", "🐉", "🐲", "🌵", "🎄", "🌲", "🌳", "🌴", "🌿", "🍀", "🍁", "🍂", "🍃",
		"🍇", "🍈", "🍉", "🍊", "🍋", "🍌", "🍍", "🥭", "🍎", "🍏", "🍐", "🍑", "🍒", "🍓", "🥝", "🍅",
		"🥥", "🥑", "🍆", "🥔", "🥕", "🌽", "🌶️", "🥒", "🥬", "🥦", "🧄", "🧅", "🍄", "🥜", "🌰", "🍞",
		"🥐", "🥖", "🥨", "🥯", "🥞", "🧇", "🧀", "🍖", "🍗", "🥩", "🥓", "🍔", "🍟", "🍕", "🌭", "🥪",
		"🌮", "🌯", "🥙", "🧆", "🥚", "🍳", "🥘", "🍲", "🥣", "🥗", "🍿", "🧈", "🧂", "🥫", "🍱", "🍘",
		"🍙", "🍚", "🍛", "🍜", "🍝", "🍠", "🍢", "🍣", "🍤", "🍥", "🥮", "🍡", "🥟", "🥠", "🥡", "🦀",
		"🍦", "🍧", "🍨", "🍩", "🍪", "🎂", "🍰", "🧁", "🥧", "🍫", "🍬", "🍭", "🍮", "🍯", "🥛", "🍼",
		"🥤", "🧃", "🧉", "🧊", "🍺", "🍻", "🥂", "🥃", "🥄", "🍴", "🍽️", "🥢",
		"⚽", "🏀", "🏈", "⚾", "🥎", "🏐", "🏉", "🎾", "🥏", "🎳", "🏆", "🥇", "🥈", "🥉",
		"🎮", "🕹️", "🎲", "🎭", "🎨", "🎬", "🎤", "🎧", "🎼", "🎹", "🥁", "🎸", "🎷", "🎺", "🎻",
		"❤️", "🧡", "💛", "💚", "💙", "💜", "🖤", "🤍", "🤎", "💔", "💕", "💞", "💓", "💗", "💖", "💘", "💝",
		"✨", "🌟", "⭐", "🌙", "☀️", "🌈", "⚡", "💫", "☄️", "❄️", "☃️", "⛄", "🔥", "💧", "🌊", "🌪️",
		"🎁", "🎀", "🎊", "🎉", "🎈", "🎃", "🎄", "🎋", "🎆", "🎇",
	}
	for _, e := range emojis {
		profileEmojis[e] = true
	}
}

func (s *API) registerUsers(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/users/search", s.handleUsersSearch)
	mux.HandleFunc("GET /api/users/{username}", s.handleUserProfile)
	mux.HandleFunc("GET /api/users/{username}/games", s.handleUserGames)
	mux.Handle("POST /api/user/emoji", s.AuthMiddlewareWrap(http.HandlerFunc(s.handleUserEmoji)))
	mux.Handle("POST /api/user/profile", s.AuthMiddlewareWrap(http.HandlerFunc(s.handleUserProfileUpdate)))
	mux.HandleFunc("GET /api/users/{username}/clubs", s.handleUserClubs)
}

// GET /api/users/search — LIKE-поиск по username_low + online-флаг.
func (s *API) handleUsersSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(auth.Lower(r.URL.Query().Get("q")))
	if len([]rune(q)) < 1 {
		platform.WriteJSON(w, http.StatusOK, []any{})
		return
	}
	ctx, cancel := dbCtx(r)
	defer cancel()
	// % и _ экранируются для LIKE: голый % в запросе матчил всех.
	esc := strings.ReplaceAll(q, "\\", "\\\\")
	esc = strings.ReplaceAll(esc, "%", "\\%")
	esc = strings.ReplaceAll(esc, "_", "\\_")
	rows, err := platform.Query(ctx, "SELECT "+auth.UserColumns()+" FROM users WHERE username_low LIKE $1 ESCAPE '\\' LIMIT 10", esc+"%")
	if err != nil {
		logErr("[UsersSearch]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		u, err := auth.RowToUser(rows.Scan)
		if err != nil || u == nil {
			continue
		}
		m := auth.SanitizeUser(u, false)
		m["online"] = s.Bridge.IsOnline(u.Username)
		out = append(out, m)
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, out)
}

// GET /api/users/:username — профиль (+ email только самому себе).
func (s *API) handleUserProfile(w http.ResponseWriter, r *http.Request) {
	username := r.PathValue("username")
	ctx, cancel := dbCtx(r)
	defer cancel()
	u, err := auth.GetUser(ctx, auth.Lower(username))
	if err != nil {
		logErr("[UserProfile]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	if u == nil {
		var deletedAt int64
		err := platform.QueryRow(ctx, `SELECT deleted_at FROM deleted_usernames WHERE username_low = $1`, auth.Lower(username)).Scan(&deletedAt)
		if err == nil {
			platform.WriteJSON(w, http.StatusNotFound, map[string]any{
				"error": "Аккаунт удалён", "deleted": true, "deletedAt": deletedAt,
			})
			return
		}
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Не найден"})
		return
	}
	// viewerIsSelf: email видит только сам владелец (verifyToken без БД).
	payload := s.Auth.Verify(r)
	isSelf := payload != nil && payload.Username != "" &&
		auth.Lower(payload.Username) == auth.Lower(u.Username)
	data := auth.SanitizeUser(u, isSelf)
	if isSelf {
		data["email"] = u.Email
	}
	data["online"] = s.Bridge.IsOnline(u.Username)
	platform.WriteJSONGzip(w, r, http.StatusOK, data)
}

// GET /api/users/:username/games — история партий (чистый SELECT).
func (s *API) handleUserGames(w http.ResponseWriter, r *http.Request) {
	u := r.PathValue("username")
	pg := shared.ParsePagination(queryMap(r), 20, 100)
	ctx, cancel := dbCtx(r)
	defer cancel()
	// Резолвим канонический ник: WHERE white = $1 регистрозависим, и
	// /api/users/Vasya/games возвращал пустую историю для пользователя Vasya.
	uRow, uErr := auth.GetUser(ctx, auth.Lower(u))
	if uErr != nil {
		logErr("[UserGames] user:", uErr)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	canonical := u
	if uRow != nil {
		canonical = uRow.Username
	}
	rows, err := platform.Query(ctx,
		`SELECT id, white, black, result, reason, moves, time_control, ended_at, berserk, accuracy, tournament_id, rated
		 FROM games WHERE white = $1 OR black = $1 ORDER BY ended_at DESC LIMIT $2 OFFSET $3`, canonical, pg.Limit, pg.Offset)
	if err != nil {
		logErr("[UserGames]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, white, black string
		var resultN, reasonN sql.NullString
		var movesRaw []byte // jsonb/text: массив ходов
		var timeControl *string
		var endedAt sql.NullInt64
		var berserkRaw []byte  // jsonb/text: {"white":false,"black":false} или NULL/null
		var accuracyRaw []byte // jsonb/text: null или объект
		var tournamentID *string
		var rated sql.NullBool
		if err := rows.Scan(&id, &white, &black, &resultN, &reasonN, &movesRaw, &timeControl, &endedAt, &berserkRaw, &accuracyRaw, &tournamentID, &rated); err != nil {
			logErr("[UserGames] scan:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
		// berserk: как в Node — отдаём то, что лежит в БД (объект), NULL/null -> null.
		var berserk any
		if len(berserkRaw) > 0 {
			if err := json.Unmarshal(berserkRaw, &berserk); err != nil {
				berserk = nil
			}
		}
		result, reason := resultN.String, reasonN.String
		// moves: отдаём настоящим JSON-массивом (как в Node), а не строкой,
		// иначе фронт считает moves.length по символам.
		var moves any = json.RawMessage("[]")
		if len(movesRaw) > 0 && json.Valid(movesRaw) {
			moves = json.RawMessage(movesRaw)
		}
		var acc any
		if len(accuracyRaw) > 0 {
			if err := json.Unmarshal(accuracyRaw, &acc); err != nil {
				acc = nil
			}
		}
		var endedAtVal any
		if endedAt.Valid {
			endedAtVal = endedAt.Int64
		}
		var tc any
		if timeControl != nil {
			tc = *timeControl
		}
		var tid any
		if tournamentID != nil {
			tid = *tournamentID
		}
		// rated: row.rated !== false — null считается true.
		out = append(out, map[string]any{
			"id": id, "white": white, "black": black,
			"result": result, "reason": reason,
			"moves": moves, "timeControl": tc,
			"endedAt": endedAtVal,
			"berserk": berserk, "accuracy": acc,
			"tournamentId": tid,
			"rated":        !rated.Valid || rated.Bool,
		})
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, out)
}

func queryMap(r *http.Request) map[string]string {
	q := r.URL.Query()
	m := map[string]string{}
	for k := range q {
		m[k] = q.Get(k)
	}
	return m
}

// POST /api/user/emoji — смена эмодзи профиля.
func (s *API) handleUserEmoji(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Emoji string `json:"emoji"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	claims := auth.UserFromCtx(r)
	if body.Emoji != "" && !profileEmojis[body.Emoji] {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Этот эмодзи запрещён"})
		return
	}
	ctx, cancel := dbCtx(r)
	defer cancel()
	if _, err := platform.Exec(ctx, `UPDATE users SET emoji = $1 WHERE id = $2`, body.Emoji, claims.UserID); err != nil {
		logErr("[Emoji]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка при сохранении эмодзи"})
		return
	}
	// Сбрасываем кэш пользователя в Node: вечный usersCache продолжал
	// отдавать старое эмодзи, а следующий saveUser() из Node затирал правку.
	s.Bridge.SyncUserInvalidate(claims.Username)
	if u, err := auth.GetUser(ctx, auth.Lower(claims.Username)); err == nil && u != nil {
		u.Emoji = body.Emoji
		auth.CacheUserPublic(u)
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "emoji": body.Emoji})
}

// POST /api/user/profile — описание + внешние рейтинги ФШР/FIDE.
func (s *API) handleUserProfileUpdate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Bio        any `json:"bio"`
		FshrRating any `json:"fshrRating"`
		FideRating any `json:"fideRating"`
	}
	if err := platform.DecodeBody(w, r, &body); err != nil {
		platform.RespondBodyError(w, err)
		return
	}
	claims := auth.UserFromCtx(r)
	ctx, cancel := dbCtx(r)
	defer cancel()

	// bio: null → '', не строка → 400.
	bioRaw := ""
	if body.Bio != nil {
		s, ok := body.Bio.(string)
		if !ok {
			platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Неверное описание"})
			return
		}
		bioRaw = s
	}
	bio := truncateRunes(shared.CleanBio(bioRaw), 400)

	fshr, fshrSet := nullableRating(body.FshrRating)
	if !fshrSet {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Рейтинг ФШР должен быть числом от 0 до 4000"})
		return
	}
	fide, fideSet := nullableRating(body.FideRating)
	if !fideSet {
		platform.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Рейтинг FIDE должен быть числом от 0 до 4000"})
		return
	}

	// Точечный UPDATE вместо полного upsert SaveUser: SaveUser писал ВСЕ поля
	// из снапшота, и пока шёл запрос, Node мог обновить рейтинг/бан/роль —
	// сохранение затирало их старыми значениями (межпроцессный lost update).
	if _, err := platform.Exec(ctx,
		`UPDATE users SET bio = $1, fshr_rating = $2, fide_rating = $3 WHERE id = $4`,
		bio, fshr, fide, claims.UserID); err != nil {
		logErr("[Profile]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Ошибка при сохранении профиля"})
		return
	}
	s.Bridge.SyncUserInvalidate(claims.Username)
	user, err := auth.GetUser(ctx, auth.Lower(claims.Username))
	if err != nil || user == nil {
		platform.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Пользователь не найден"})
		return
	}
	user.Bio = bio
	user.FshrRating = fshr
	user.FideRating = fide
	auth.CacheUserPublic(user)

	var fshrOut any
	if user.FshrRating != nil {
		fshrOut = *user.FshrRating
	}
	var fideOut any
	if user.FideRating != nil {
		fideOut = *user.FideRating
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"bio": user.Bio, "fshrRating": fshrOut, "fideRating": fideOut})
}

// nullableRating — (” | undefined | null) → null; НЕ-число → ошибка
// (Node: Number.isFinite проверяет именно число; '1234' строкой — ошибка).
func nullableRating(v any) (*int, bool) {
	if v == nil {
		return nil, true
	}
	// ('' | undefined | null) → null (Node: fshrRating === '' || undefined).
	if s, isStr := v.(string); isStr && s == "" {
		return nil, true
	}
	f, ok := v.(float64)
	if !ok || f != f {
		return nil, false
	}
	if f < 0 || f > 4000 {
		return nil, false
	}
	i := int(f)
	return &i, true
}

// GET /api/users/:username/clubs — клубы пользователя (клубы остаются в Node,
// но таблица clubs общая — читаем её напрямую).
func (s *API) handleUserClubs(w http.ResponseWriter, r *http.Request) {
	uname := auth.Lower(r.PathValue("username"))
	ctx, cancel := dbCtx(r)
	defer cancel()
	rows, err := platform.Query(ctx,
		`SELECT id, name, description, created_at, created_by, admins, members, member_count, official
		 FROM clubs ORDER BY member_count DESC`)
	if err != nil {
		logErr("[UserClubs]", err)
		platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, name, createdBy string
		var description sql.NullString
		var createdAt int64
		var adminsJSON, membersJSON []byte
		var memberCount int
		var official bool
		if err := rows.Scan(&id, &name, &description, &createdAt, &createdBy, &adminsJSON, &membersJSON, &memberCount, &official); err != nil {
			logErr("[UserClubs] scan:", err)
			platform.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
			return
		}
		var admins, members []string
		_ = jsonUnmarshal(adminsJSON, &admins)
		_ = jsonUnmarshal(membersJSON, &members)
		for _, m := range members {
			if auth.Lower(m) == uname {
				desc := description.String
				out = append(out, map[string]any{
					"id": id, "name": name, "description": desc,
					"memberCount": memberCount, "admins": orEmptyList(admins), "members": orEmptyList(members),
					"createdBy": createdBy, "official": official,
				})
				break
			}
		}
	}
	platform.WriteJSONGzip(w, r, http.StatusOK, out)
}

func orEmptyList(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

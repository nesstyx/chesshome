// users.go — порт работы с пользователями из core.js:
// rowToUser, usersCache (LRU-подобный, 100k), getUser, saveUser,
// sanitizeUser / adminSanitizeUser, isSiteAdmin, isVip, каталог значков.
package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"chesshome-go/internal/platform"
)

// User — объект пользователя в том же виде, что rowToUser в core.js.
type User struct {
	ID              string
	Username        string
	UsernameLow     string
	Email           *string
	PasswordHash    string
	Rating          int
	GamesPlayed     int
	Wins            int
	Losses          int
	Draws           int
	Avatar          *string
	Role            string
	Banned          bool
	BanReason       *string
	ShadowBanned    bool
	ShadowBanReason *string
	CreatedAt       int64
	CreatedFromIP   *string
	CreatedDeviceID *string
	PuzzleRating    *int
	PuzzleSolved    *int
	PuzzleAttempted *int
	StormBest       int
	StormRuns       int
	Emoji           string
	Bio             string
	FshrRating      *int
	FideRating      *int
	VipUntil        *int64
	Badges          []string
}

// RowToUser — маппинг строки users из БД. Колонки повторяют SELECT * FROM users.
// Возвращает (nil, nil) для sql.ErrNoRows и (nil, err) для реальных ошибок
// БД: раньше любая ошибка Scan превращалась в «пользователь не найден»,
// и обрыв соединения отдавал клиентам 401/404 вместо 503.
func RowToUser(scan func(dest ...any) error) (*User, error) {
	u := &User{
		Role: "user",
	}
	var createdAt sql.NullInt64
	var badges []byte // jsonb
	var rating sql.NullInt64
	var gamesPlayed, wins, losses, draws sql.NullInt64
	var stormBest, stormRuns sql.NullInt64
	var emoji, bio sql.NullString
	var avatar, role, banReason, shadowBanReason, email, createdFromIP, createdDeviceID sql.NullString
	var shadowBanned sql.NullBool
	var banned sql.NullBool
	var puzzleRating, puzzleSolved, puzzleAttempted, fshr, fide sql.NullInt64
	var vipUntil sql.NullInt64

	err := scan(
		&u.ID, &u.Username, &u.UsernameLow, &email, &u.PasswordHash,
		&rating, &gamesPlayed, &wins, &losses, &draws,
		&avatar, &role, &banned, &banReason,
		&createdAt, &createdFromIP, &createdDeviceID, &emoji, &bio,
		&fshr, &fide, &vipUntil, &shadowBanned, &shadowBanReason,
		&badges, &puzzleRating, &puzzleSolved, &puzzleAttempted,
		&stormBest, &stormRuns,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if rating.Valid {
		u.Rating = int(rating.Int64)
	}
	u.GamesPlayed = int(gamesPlayed.Int64)
	u.Wins = int(wins.Int64)
	u.Losses = int(losses.Int64)
	u.Draws = int(draws.Int64)
	u.Email = nullStringPtr(email)
	u.Avatar = nullStringPtr(avatar)
	if role.Valid && role.String != "" {
		u.Role = role.String
	}
	u.Banned = banned.Bool
	u.BanReason = nullStringPtr(banReason)
	u.ShadowBanned = shadowBanned.Bool
	u.ShadowBanReason = nullStringPtr(shadowBanReason)
	u.CreatedAt = createdAt.Int64
	u.CreatedFromIP = nullStringPtr(createdFromIP)
	u.CreatedDeviceID = nullStringPtr(createdDeviceID)
	u.PuzzleRating = nullIntPtr(puzzleRating)
	u.PuzzleSolved = nullIntPtr(puzzleSolved)
	u.PuzzleAttempted = nullIntPtr(puzzleAttempted)
	u.StormBest = int(stormBest.Int64)
	u.StormRuns = int(stormRuns.Int64)
	u.Emoji = emoji.String
	u.Bio = bio.String
	u.FshrRating = nullIntPtr(fshr)
	u.FideRating = nullIntPtr(fide)
	if vipUntil.Valid {
		v := vipUntil.Int64
		u.VipUntil = &v
	}
	if len(badges) > 0 {
		_ = json.Unmarshal(badges, &u.Badges)
	}
	if u.Badges == nil {
		u.Badges = []string{}
	}
	return u, nil
}

func nullStringPtr(n sql.NullString) *string {
	if !n.Valid {
		return nil
	}
	s := n.String
	return &s
}

func nullIntPtr(n sql.NullInt64) *int {
	if !n.Valid {
		return nil
	}
	v := int(n.Int64)
	return &v
}

const userColumns = `id, username, username_low, email, password_hash,
        rating, games_played, wins, losses, draws,
        avatar, role, banned, ban_reason,
        created_at, created_from_ip, created_device_id, emoji, bio,
        fshr_rating, fide_rating, vip_until, shadow_banned, shadow_ban_reason,
        badges, puzzle_rating, puzzle_solved, puzzle_attempted,
        storm_best, storm_runs`

// ── Кэш пользователей (usersCache в core.js, максимум 100 000 записей)
// TTL 5 секунд: все мутации пользователя (бан, смена роли) делает Node, и
// без TTL закэшированная роль admin жила вечно — лишённый прав админ
// продолжал модерировать blog/news (tokenOnly-роуты читают кэш).
type userCacheEntry struct {
	u  *User
	at int64
}

const userCacheTTLms = int64(5000)

var (
	cacheMu    sync.Mutex
	usersCache = map[string]*userCacheEntry{}
	cacheMax   = 100000
)

// cloneUser — глубокая копия для кэша: кэш возвращает указатели *User, и
// другой обработчик в это время мутировал поля того же объекта (гонка).
func cloneUser(u *User) *User {
	if u == nil {
		return nil
	}
	c := *u
	c.Badges = append([]string(nil), u.Badges...)
	return &c
}

func cacheUser(u *User) {
	if u == nil {
		return
	}
	key := u.UsernameLow
	if key == "" {
		key = lower(u.Username)
	}
	snapshot := cloneUser(u)
	cacheMu.Lock()
	defer cacheMu.Unlock()
	// cacheOrder больше не ведём: при коротком TTL вытеснение по нему не
	// срабатывало никогда, а слайс рос с каждым повторным cacheUser (утечка).
	if len(usersCache) >= cacheMax {
		nowMs := time.Now().UnixMilli()
		for k, e := range usersCache {
			if nowMs-e.at > userCacheTTLms {
				delete(usersCache, k)
			}
		}
		if len(usersCache) >= cacheMax {
			for k := range usersCache {
				delete(usersCache, k)
				break
			}
		}
	}
	usersCache[key] = &userCacheEntry{u: snapshot, at: time.Now().UnixMilli()}
}

func cacheGet(key string) *User {
	cacheMu.Lock()
	e, ok := usersCache[key]
	if !ok {
		cacheMu.Unlock()
		return nil
	}
	if time.Now().UnixMilli()-e.at > userCacheTTLms {
		delete(usersCache, key)
		cacheMu.Unlock()
		return nil
	}
	cacheMu.Unlock()
	return cloneUser(e.u)
}

func cacheDelete(key string) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	delete(usersCache, key)
}

// GetUser — по username_low. Кэш с TTL 5с: Node держит вечный кэш в своей
// памяти, Go не может мгновенно узнавать о чужих банах, поэтому TTL короткий.
func GetUser(ctx context.Context, usernameLow string) (*User, error) {
	if u := cacheGet(usernameLow); u != nil {
		return u, nil
	}
	row := platform.QueryRow(ctx, "SELECT "+userColumns+" FROM users WHERE username_low = $1", usernameLow)
	u, err := RowToUser(row.Scan)
	if err != nil {
		return nil, err
	}
	if u != nil {
		cacheUser(u)
	}
	return u, nil
}

// GetUserFresh — как GetUser, но мимо кэша (критичные проверки).
func GetUserFresh(ctx context.Context, usernameLow string) (*User, error) {
	row := platform.QueryRow(ctx, "SELECT "+userColumns+" FROM users WHERE username_low = $1", usernameLow)
	u, err := RowToUser(row.Scan)
	if err != nil {
		return nil, err
	}
	if u != nil {
		cacheUser(u)
	}
	return u, nil
}

// SaveUser — DEPRECATED: полный upsert всех колонок по снапшоту несёт риск
// lost update (параллельное изменение полей другим сервисом затирается).
// Новые места должны использовать точечные UPDATE по конкретным полям.
// Бан-кик сокетов здесь нет — сокеты живут в Node.js.
func SaveUser(ctx context.Context, u *User) error {
	badgesJSON, _ := json.Marshal(orEmptyBadges(u.Badges))
	_, err := platform.Exec(ctx, `
                INSERT INTO users (id, username, username_low, email, password_hash, rating,
                        games_played, wins, losses, draws, avatar, role, banned, ban_reason,
                        created_at, created_from_ip, created_device_id, emoji, bio, fshr_rating, fide_rating,
                        vip_until, shadow_banned, shadow_ban_reason, badges)
                VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25)
                ON CONFLICT (id) DO UPDATE SET
                        password_hash=$5, rating=$6, games_played=$7, wins=$8, losses=$9, draws=$10,
                        avatar=$11, role=$12, banned=$13, ban_reason=$14, emoji=$18,
                        bio=$19, fshr_rating=$20, fide_rating=$21, vip_until=$22,
                        shadow_banned=$23, shadow_ban_reason=$24, badges=$25
        `, u.ID, u.Username, lower(u.Username), u.Email, u.PasswordHash,
		u.Rating, u.GamesPlayed, u.Wins, u.Losses, u.Draws,
		u.Avatar, orDefault(u.Role, "user"), u.Banned, u.BanReason,
		u.CreatedAt, u.CreatedFromIP, u.CreatedDeviceID, u.Emoji,
		u.Bio, u.FshrRating, u.FideRating,
		u.VipUntil, u.ShadowBanned, u.ShadowBanReason,
		string(badgesJSON))
	if err == nil {
		cacheUser(u)
	}
	return err
}

// LogAdminAction — общий журнал действий админов (см. core.js).
func LogAdminAction(ctx context.Context, admin, action, target string, details any) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("[AdminLog] panic: %v", rec)
		}
	}()
	// Дедлайн на запись журнала: вызовы с context.Background() без таймаута
	// могли копить горутины при деградации БД.
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	detailStr := ""
	if details != nil {
		if b, err := json.Marshal(details); err == nil {
			detailStr = string(b)
		}
	} else {
		detailStr = "null"
	}
	_, err := platform.Exec(ctx,
		"INSERT INTO admin_action_log (id, admin, action, target, details, created_at) VALUES ($1,$2,$3,$4,$5,$6)",
		uuidStr(), admin, action, nullIfEmpty(target), detailStr, time.Now().UnixMilli())
	if err != nil {
		log.Printf("[AdminLog] %v", err)
	}
}

// ── Значки профиля (USER_BADGES в core.js)
var userBadges = map[string]struct{ Title, Img string }{
	"winner": {Title: "Победитель сезона", Img: "/img/seasons/winner.png"},
}

type Badge struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Img   string `json:"img"`
}

func GetUserBadges(u *User) []Badge {
	out := []Badge{}
	if u == nil {
		return out
	}
	for _, id := range u.Badges {
		if b, ok := userBadges[id]; ok {
			out = append(out, Badge{ID: id, Title: b.Title, Img: b.Img})
		}
	}
	return out
}

// IsVip — значок временный: активен, пока vipUntil в будущем.
func IsVip(u *User) bool {
	return u != nil && u.VipUntil != nil && *u.VipUntil > time.Now().UnixMilli()
}

// IsSiteAdmin — роль 'admin' в БД либо legacy-ники bootstrap (см. core.js).
func IsSiteAdmin(u *User) bool {
	if u != nil {
		return u.Role == "admin"
	}
	return false
}

// IsSiteAdminName — проверка по имени, как isSiteAdmin(username) в Node:
// сначала кэш/БД, затем legacy-список.
func IsSiteAdminName(ctx context.Context, username string) bool {
	if username == "" {
		return false
	}
	low := lower(username)
	if u, err := GetUser(ctx, low); err == nil && u != nil {
		return u.Role == "admin"
	}
	return low == "chesshome" || low == "marina64"
}

// SanitizeUser — точный порт sanitizeUser (core.js). viewerIsSelf=true —
// это сам владелец профиля, статус теневого бана от него скрывается.
func SanitizeUser(u *User, viewerIsSelf bool) map[string]any {
	shadowVisible := u.ShadowBanned && !viewerIsSelf
	banReason := (*string)(nil)
	if u.Banned {
		banReason = u.BanReason
	} else if shadowVisible {
		if u.ShadowBanReason != nil {
			banReason = u.ShadowBanReason
		} else {
			r := "Нарушение правил"
			banReason = &r
		}
	}
	if banReason == nil {
		banReason = nil
	}

	puzzleRating := 1200
	if u.PuzzleRating != nil {
		puzzleRating = *u.PuzzleRating
	}
	puzzleSolved := 0
	if u.PuzzleSolved != nil {
		puzzleSolved = *u.PuzzleSolved
	}
	puzzleAttempted := 0
	if u.PuzzleAttempted != nil {
		puzzleAttempted = *u.PuzzleAttempted
	}
	vip := IsVip(u)
	vipUntil := any(nil)
	if vip {
		vipUntil = u.VipUntil
	}
	role := u.Role
	if role == "" {
		role = "user"
	}
	var fshr, fide any = nil, nil
	if u.FshrRating != nil {
		fshr = u.FshrRating
	}
	if u.FideRating != nil {
		fide = u.FideRating
	}
	avatar := any(nil)
	if u.Avatar != nil {
		avatar = u.Avatar
	}
	return map[string]any{
		"id": u.ID, "username": u.Username, "rating": u.Rating,
		"gamesPlayed": u.GamesPlayed, "wins": u.Wins, "losses": u.Losses, "draws": u.Draws,
		"createdAt": u.CreatedAt, "avatar": avatar, "role": role,
		"banned":        (u.Banned || shadowVisible),
		"banReason":     banReason,
		"puzzle_rating": puzzleRating, "puzzle_solved": puzzleSolved,
		"puzzle_attempted": puzzleAttempted, "emoji": u.Emoji,
		"bio": u.Bio, "fshrRating": fshr, "fideRating": fide,
		"vip": vip, "vipUntil": vipUntil,
		"badges": GetUserBadges(u),
	}
}

func orEmptyBadges(b []string) []string {
	if b == nil {
		return []string{}
	}
	return b
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func uuidStr() string { return uuid.NewString() }

func lower(s string) string {
	// strings.ToLower — аналог JS toLowerCase (юникод, включая кириллицу).
	return strings.ToLower(s)
}

func Lower(s string) string { return lower(s) }

// UserColumns — явный список колонок users в порядке RowToUser
// (SELECT * сканируется по позициям нельзя — порядок колонок не гарантирован).
func UserColumns() string { return userColumns }

// CacheUserPublic — обновление кэша после локальной правки поля
// (аналог `if (user) user.emoji = emoji` в Node).
func CacheUserPublic(u *User) { cacheUser(u) }

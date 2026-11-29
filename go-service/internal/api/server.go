// Package api — REST-домены, перенесённые из Node.js в Go.
//
// server.go — сборка роутера. Контракт HTTP 1:1 с Express-версией:
// те же пути, методы, JSON-поля, статусы и тексты ошибок, чтобы
// фронтенд в public/ не менялся вообще.
package api

import (
	"net/http"
	"time"

	"chesshome-go/internal/auth"
	"chesshome-go/internal/bridge"
	"chesshome-go/internal/platform"
)

// Deps — общие зависимости всех доменов.
type Deps struct {
	Cfg     *platform.Config
	Bridge  *bridge.Client
	Limiter *Limiters
}

type Limiters struct {
	General    *platform.RateLimiter // limiterGeneral (вешался на все запросы в Node)
	Strict     *platform.RateLimiter // limiterStrict
	Quests     *platform.RateLimiter // limiterQuests (per-user)
	ChangelogW *platform.RateLimiter // limiterWrite changelog.js (40/мин на IP)
	ChatHist   *platform.RateLimiter // 120/мин на IP (chat_history.js)
}

func NewLimiters() *Limiters {
	return &Limiters{
		General:    platform.NewRateLimiter(60000, 10000),
		Strict:     platform.NewRateLimiter(60000, 900),
		Quests:     platform.NewRateLimiter(60000, 5),
		ChangelogW: platform.NewRateLimiter(60000, 40),
		ChatHist:   platform.NewRateLimiter(60000, 120),
	}
}

type API struct {
	*Deps
	Auth *auth.Service
}

// Router собирает весь mux migrated-доменов.
func Router(d *Deps) *http.ServeMux {
	s := &API{
		Deps: d,
		Auth: &auth.Service{Secret: d.Cfg.JWTSecret},
	}
	mux := http.NewServeMux()

	s.registerLeaderboard(mux)
	s.registerUsers(mux)
	s.registerFollow(mux)
	s.registerQuests(mux)
	s.registerStats(mux)
	s.registerChangelog(mux)
	s.registerBlog(mux)
	s.registerNews(mux)
	s.registerForum(mux)
	s.registerDevDiary(mux)
	s.registerBroadcasts(mux)
	s.registerDurka(mux)
	s.registerChatHistory(mux)

	// Fallback — как app.get('*')/app.all('/api/*') в routes/index.js:
	// GET/HEAD → «Не найдено», остальные методы → «Эндпоинт не найден».
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		platform.APINotFound(w, r)
	})
	return mux
}

// Handler — готовая цепочка мидлварей для API-сервера.
func Handler(d *Deps) http.Handler {
	mux := Router(d)
	var h http.Handler = mux
	// Общий лимит 10000/мин на IP — как limiterGeneral в core.js (Node вешал
	// его на ВСЕ запросы, включая те, что теперь уходят в Go).
	h = platform.RateLimit(d.Limiter.General, "Слишком много запросов. Подождите немного.")(h)
	h = platform.Recover(h)
	h = platform.CORS(d.Cfg.SiteURL)(h)
	h = platform.SecurityHeaders(h)
	return h
}

// now — единая точка времени (удобно для тестов).
var now = func() time.Time { return time.Now() }

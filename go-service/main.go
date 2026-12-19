// main.go — точка входа Go-сервиса ChessHome.
//
// Один процесс поднимает два HTTP-слушателя (оба только на loopback):
//
//	127.0.0.1:GO_PORT (8081) — расчёт рейтинга Elo для Node.js (как раньше);
//	127.0.0.1:GO_API_PORT (8082) — REST API, перенесённый из Node.js,
//	  его вызывает nginx (nginx-go-location.conf).
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"regexp"
	"time"

	"chesshome-go/internal/api"
	"chesshome-go/internal/bridge"
	"chesshome-go/internal/platform"
	"chesshome-go/ratingsystem"

	"encoding/json"
	"math"
)

type ratingRequest struct {
	WhiteRating float64 `json:"whiteRating"`
	BlackRating float64 `json:"blackRating"`
	Result      string  `json:"result"` // "white" | "black" | "draw"
}

type ratingResponse struct {
	WhiteRating int `json:"whiteRating"`
	BlackRating int `json:"blackRating"`
}

// Debug-эндпоинты /test и /dbtest УДАЛЕНЫ (аудит безопасности, пункт M5).

// ratingHandler — POST /api/rating/calculate: расчёт Elo, вызывается Node.
func ratingHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var req ratingRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	var whiteScore float64
	switch req.Result {
	case "white":
		whiteScore = 1
	case "black":
		whiteScore = 0
	case "draw":
		whiteScore = 0.5
	default:
		http.Error(w, "bad result", http.StatusBadRequest)
		return
	}
	if req.WhiteRating < 100 || req.WhiteRating > 4000 || req.BlackRating < 100 || req.BlackRating > 4000 {
		http.Error(w, "bad rating", http.StatusBadRequest)
		return
	}
	newWhite := ratingsystem.CalculateRating(req.WhiteRating, req.BlackRating, whiteScore)
	newBlack := ratingsystem.CalculateRating(req.BlackRating, req.WhiteRating, 1-whiteScore)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(ratingResponse{
		WhiteRating: int(math.Round(newWhite)),
		BlackRating: int(math.Round(newBlack)),
	})
}

// Отклоняются только «джентльменские» дефолты ЦЕЛИКОМ: суффикс secret$
// раньше банил любой криптостойкий ключ, случайно заканчивающийся на слово.
var defaultSecretRe = regexp.MustCompile(`(?i)^(change_me|changeme|your_jwt_secret|secret)$`)

func main() {
	log.SetFlags(log.LstdFlags)

	cfg := platform.Load()
	platform.CurrentConfig = cfg

	// Проверка секрета — та же, что в Node core.js main(): слабый/дефолтный
	// секрет запрещает старт (иначе JWT Go-сервиса и Node разойдутся или
	// токены станут подделываемыми).
	if cfg.JWTSecret == "" || len(cfg.JWTSecret) < 32 || defaultSecretRe.MatchString(cfg.JWTSecret) {
		log.Println("FATAL: JWT_SECRET не задан/слишком короткий/дефолтный. Сгенерируйте сильный секрет (.env):")
		log.Println(`   node -e "console.log(require('crypto').randomBytes(48).toString('hex'))"`)
		os.Exit(1)
	}
	if cfg.DatabaseURL == "" {
		log.Println("FATAL: DATABASE_URL не задан")
		os.Exit(1)
	}

	log.Println("Подключение к PostgreSQL...")
	if err := platform.ConnectDB(cfg.DatabaseURL); err != nil {
		log.Fatalf("FATAL: %v", err)
	}
	log.Println("PostgreSQL подключён")

	// Идемпотентная схема: те же CREATE TABLE IF NOT EXISTS, что выполнял
	// Node при старте (changelog/broadcasts/deleted_usernames/chat-индекс).
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := api.EnsureSchemas(ctx); err != nil {
		cancel()
		log.Fatalf("FATAL: инициализация схемы БД: %v", err)
	}
	cancel()

	// Мост к Node: presence, automod-события, зеркалирование кэшей.
	br := bridge.New(cfg.NodeInternalURL, cfg.InternalBridgeSecret)
	stop := make(chan struct{})
	defer close(stop)
	br.StartPresencePoller(stop)

	// ── Слушатель 1: рейтинг-эндпоинт для Node (как раньше, порт 8081) ──
	ratingMux := http.NewServeMux()
	ratingMux.HandleFunc("/api/rating/calculate", ratingHandler)
	ratingSrv := &http.Server{
		Addr:              "127.0.0.1:" + cfg.GOPort,
		Handler:           ratingMux,
		ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout:       3 * time.Second,
		WriteTimeout:      3 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	go func() {
		log.Printf("Go-сервис рейтинга слушает 127.0.0.1:%s", cfg.GOPort)
		log.Fatal(ratingSrv.ListenAndServe())
	}()

	// ── Слушатель 2: REST API для nginx (порт 8082) ────────────────────
	deps := &api.Deps{Cfg: cfg, Bridge: br, Limiter: api.NewLimiters()}
	apiSrv := &http.Server{
		Addr:              "127.0.0.1:" + cfg.GOAPIPort,
		Handler:           api.Handler(deps),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	log.Printf("Go API слушает 127.0.0.1:%s", cfg.GOAPIPort)
	log.Fatal(apiSrv.ListenAndServe())
}

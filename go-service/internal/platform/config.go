// Package platform — общая инфраструктура Go-сервиса (конфиг, БД, HTTP-хелперы).
//
// config.go — переменные окружения. Те же имена, что использует Node.js,
// чтобы сервис запускался из одного и того же .env без дублей.
package platform

import (
	"log"
	"os"
	"strconv"
	"time"
)

type Config struct {
	DatabaseURL string
	JWTSecret   string

	// Порты и адреса
	GOAPIPort string // HTTP API для nginx (дефолт 8082, только loopback)
	GOPort    string // рейтинг-эндпоинт для Node.js (дефолт 8081, только loopback)

	// Мост к Node.js (presence, automod, синхронизация кэшей)
	NodeInternalURL      string
	InternalBridgeSecret string

	// CORS — как cors() в core.js: чужие origin не получают allow-заголовков
	SiteURL string

	// TRUST_PROXY — как в Express: число доверенных proxy-хопов или 'loopback'
	TrustProxyHops int
	TrustProxyLoop bool

	// Квесты (Сезон 2)
	SeasonStart time.Time

	// Секреты внешних скриптов
	BroadcastPushKey string
	DurkaAdminKey    string

	// Каталог public/ — для /api/upload (обложки новостей пишутся туда же,
	// куда их отдаёт статика nginx)
	PublicDir string
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// CurrentConfig — глобальная ссылка, заполненная в main(). Нужна хелперам
// (GetIP и т.п.), которым неудобно тащить конфиг через все сигнатуры.
var CurrentConfig *Config

func Load() *Config {
	c := &Config{
		DatabaseURL:          os.Getenv("DATABASE_URL"),
		JWTSecret:            os.Getenv("JWT_SECRET"),
		GOAPIPort:            getenv("GO_API_PORT", "8082"),
		GOPort:               getenv("GO_PORT", "8081"),
		NodeInternalURL:      getenv("NODE_INTERNAL_URL", "http://127.0.0.1:10000"),
		InternalBridgeSecret: os.Getenv("INTERNAL_BRIDGE_SECRET"),
		SiteURL:              getenv("SITE_URL", "https://chesshome.pro"),
		BroadcastPushKey:     os.Getenv("BROADCAST_PUSH_KEY"),
		DurkaAdminKey:        os.Getenv("DURKA_ADMIN_KEY"),
		PublicDir:            getenv("PUBLIC_DIR", "public"),
	}

	// TRUST_PROXY: число хопов или 'loopback' (дефолт, как в core.js).
	tp := os.Getenv("TRUST_PROXY")
	if tp == "" {
		c.TrustProxyLoop = true
	} else if n, err := strconv.Atoi(tp); err == nil && n >= 0 {
		c.TrustProxyHops = n
	} else if tp == "loopback" {
		c.TrustProxyLoop = true
	} else {
		// Подсети/имена не поддерживаем (в Node они были, но реально
		// используются число или дефолт) — ведём себя как loopback и пишем в лог.
		log.Printf("[config] TRUST_PROXY=%q не поддержан, используется loopback", tp)
		c.TrustProxyLoop = true
	}

	// SEASON_START — ISO-дата; дефолт 1 сентября 2026 UTC (см. routes/quests.js).
	if s := os.Getenv("SEASON_START"); s != "" {
		if t, ok := parseISOFlex(s); ok {
			c.SeasonStart = t
		} else {
			log.Printf("[config] SEASON_START=%q не распознан, используется дефолт", s)
		}
	}
	if c.SeasonStart.IsZero() {
		c.SeasonStart = time.Date(2026, time.September, 1, 0, 0, 0, 0, time.UTC)
	}
	return c
}

// parseISOFlex — Date.parse в JS принимает и '2026-09-01', и полный ISO.
func parseISOFlex(s string) (time.Time, bool) {
	layouts := []string{
		time.RFC3339Nano, time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// IsProd — NODE_ENV === 'production' (используется для secure-cookie флага).
func IsProd() bool {
	return os.Getenv("NODE_ENV") == "production"
}

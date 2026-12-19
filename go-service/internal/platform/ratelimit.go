// ratelimit.go — порт security/rate-limiter.js без изменений семантики.
// Окно фиксированное, счётчик на ключ (обычно IP), переполнение карты
// вытесняет самую старую запись.
package platform

import (
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"
)

type rateEntry struct {
	count   int
	resetAt int64
}

type RateLimiter struct {
	mu         sync.Mutex
	windowMs   int64
	max        int
	store      map[string]*rateEntry
	maxEntries int
	order      []string // FIFO ключей для вытеснения
	lastSweep  int64
}

func NewRateLimiter(windowMs int64, max int) *RateLimiter {
	return &RateLimiter{
		windowMs:   windowMs,
		max:        max,
		store:      make(map[string]*rateEntry),
		maxEntries: 200000,
		lastSweep:  time.Now().UnixMilli(),
	}
}

type RateResult struct {
	Allowed bool
	Count   int
	Max     int
}

func (l *RateLimiter) Check(key string) RateResult {
	now := time.Now().UnixMilli()
	l.mu.Lock()
	defer l.mu.Unlock()

	// Ленивая чистка просроченных записей — раз в минуту, как setInterval в JS.
	// order пересобирается СОРТИРОВКОЙ по resetAt: итерация map в Go
	// недетерминирована, и вытеснение после sweep выбрасывало случайные
	// живые ключи (сброс лимита активным клиентам).
	if now-l.lastSweep > 60000 {
		for k, e := range l.store {
			if now > e.resetAt {
				delete(l.store, k)
			}
		}
		l.order = l.order[:0]
		for k, e := range l.store {
			l.order = append(l.order, k)
			_ = e
		}
		sort.Slice(l.order, func(i, j int) bool {
			ei, oki := l.store[l.order[i]]
			ej, okj := l.store[l.order[j]]
			if !oki {
				return false
			}
			if !okj {
				return true
			}
			return ei.resetAt < ej.resetAt
		})
		l.lastSweep = now
	}

	e, ok := l.store[key]
	if ok && now > e.resetAt {
		// Просроченная запись: сбрасываем счётчик НА МЕСТЕ, не пере-добавляя
		// ключ в order — раньше ключ задваивался в очереди вытеснения, и FIFO
		// мог выкинуть живой ключ (сброс лимита активному клиенту).
		e.count = 0
		e.resetAt = now + l.windowMs
	}
	if !ok {
		if len(l.store) >= l.maxEntries {
			// Вытеснение при переполнении — ДО вставки новой записи;
			// записи, которых в карте уже нет (удалены), пропускаем.
			for len(l.order) > 0 {
				oldest := l.order[0]
				l.order = l.order[1:]
				if _, exists := l.store[oldest]; exists {
					delete(l.store, oldest)
					break
				}
			}
		}
		e = &rateEntry{count: 0, resetAt: now + l.windowMs}
		l.store[key] = e
		l.order = append(l.order, key)
	}
	e.count++
	return RateResult{Allowed: e.count <= l.max, Count: e.count, Max: l.max}
}

// RateLimit — express-мидлварь rateLimit(limiter, message) из rate-limiter.js:
// заголовки X-RateLimit-* на каждом ответе, 429 JSON при превышении.
func RateLimit(l *RateLimiter, message string) func(http.Handler) http.Handler {
	if message == "" {
		message = "Слишком много запросов. Подождите немного."
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			res := l.Check(GetIP(r))
			w.Header().Set("X-RateLimit-Limit", strconv.Itoa(res.Max))
			w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(maxInt(0, res.Max-res.Count)))
			if !res.Allowed {
				WriteJSON(w, http.StatusTooManyRequests, map[string]any{"error": message})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

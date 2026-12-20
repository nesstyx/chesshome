// helpers.go — общие мелочи для доменных хендлеров.
package api

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"chesshome-go/internal/bridge"
	"chesshome-go/internal/platform"
)

func logErr(args ...any) { log.Println(args...) }

func firstNonNil(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// dbCtx — запросы к БД с таймаутом (аналог connectionTimeoutMillis 5с в db.js).
func dbCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 8*time.Second)
}

// bridgeEvent — событие автомодерации для Node-движка (moderation.record).
func bridgeEvent(username, channel, text string) bridge.AutomodEvent {
	return bridge.AutomodEvent{Username: username, Channel: channel, Text: text}
}

// jsNumber — семантика Number(value) из JS для полей, которые фронт может
// прислать и числом, и строкой (”, '123'). ok=false ⇒ NaN.
func jsNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, true // Number(null) === 0
	case float64:
		return x, true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, true
		}
		f, err := strconv.ParseFloat(s, 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
func jsonMarshal(v any) []byte            { b, _ := json.Marshal(v); return b }
func ptrInt64(v int64) *int64             { return &v }
func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// truncateRunes — s.slice(0, n) в JS режет по кодовым единицам UTF-16;
// для практических текстов (кириллица/латиница/эмодзи) режем по рунам.
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// parseIntQuery — parseInt из JS: 'abc' → NaN → дефолт 0 у вызывающего.
func parseIntQuery(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0
	}
	return n
}

// sortSliceStable — обёртка sort.SliceStable (мало ли где пригодится).
func sortSliceStable[T any](list []T, less func(i, j int) bool) { sort.SliceStable(list, less) }

// EnsureSharedSchema — deleted_usernames (routes/_shared.js) и индекс
// истории чата (chat_history.js) — то, что Node создавал при старте.
// Возвращает ошибку: сервис не должен стартовать с отсутствующими таблицами.
func EnsureSharedSchema(ctx context.Context) error {
	var firstErr error
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS deleted_usernames (
		   username_low TEXT PRIMARY KEY,
		   deleted_at   BIGINT NOT NULL
		 )`,
		`CREATE INDEX IF NOT EXISTS idx_chat_messages_ts ON chat_messages (timestamp DESC)`,
	} {
		if _, err := platform.Exec(ctx, ddl); err != nil {
			logErr("[Schema]", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// EnsureSchemas — единая инициализация схемы для main(): любая ошибка
// останавливает запуск вместо тихой работы с отсутствующими таблицами.
func EnsureSchemas(ctx context.Context) error {
	if err := EnsureChangelogSchema(ctx); err != nil {
		return err
	}
	if err := EnsureBroadcastSchema(ctx); err != nil {
		return err
	}
	return EnsureSharedSchema(ctx)
}

// json.go — кодирование/декодирование JSON с контрактом Express.
//
// express.json({limit:'2mb'}) даёт:
//   - тело больше 2 МБ  → 413 {"error":"Слишком большой запрос"}
//   - битый JSON        → 400 {"error":"Некорректный JSON в запросе"}
//   - пустое тело       → {}
//
// Финальный error-хендлер routes/index.js отвечает на прочие ошибки
// 500 {"error":"Внутренняя ошибка сервера"} — этот же текст отдаём из
// recover-мидлвари.
package platform

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

const MaxBodyBytes = 2 * 1024 * 1024 // лимит express.json в core.js

func WriteJSON(w http.ResponseWriter, status int, v any) {
	buf, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "marshal error", http.StatusInternalServerError)
		return
	}
	header := w.Header()
	if header.Get("Content-Type") == "" {
		header.Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	_, _ = w.Write(buf)
}

// WriteJSONGzip — то же, но с gzip, если клиент его просил (аналог compression
// в Node: браузеры всегда шлют Accept-Encoding: gzip).
func WriteJSONGzip(w http.ResponseWriter, r *http.Request, status int, v any) {
	buf, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "marshal error", http.StatusInternalServerError)
		return
	}
	header := w.Header()
	header.Set("Content-Type", "application/json")
	// Vary ставится и на несжатый ответ: иначе кэш мог отдать gzip-версию
	// клиенту без Accept-Encoding: gzip.
	header.Set("Vary", "Accept-Encoding")
	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.WriteHeader(status)
		_, _ = w.Write(buf)
		return
	}
	header.Set("Content-Encoding", "gzip")
	w.WriteHeader(status)
	gz := gzip.NewWriter(w)
	_, _ = gz.Write(buf)
	_ = gz.Close()
}

var (
	ErrBodyTooLarge = errors.New("entity.too.large")
	ErrBadJSON      = errors.New("entity.parse.failed")
)

// DecodeBody — чтение JSON-тела с лимитом 2 МБ и express-совместимыми
// ошибками. Пустое тело эквивалентно {} (так делает body-parser).
func DecodeBody(w http.ResponseWriter, r *http.Request, dst any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxBodyBytes+1))
	if err != nil {
		return ErrBadJSON
	}
	if len(body) > MaxBodyBytes {
		return ErrBodyTooLarge
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return ErrBadJSON
	}
	return nil
}

// RespondBodyError — превращает ошибку DecodeBody в express-ответ.
func RespondBodyError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrBodyTooLarge):
		WriteJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "Слишком большой запрос"})
	default:
		WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Некорректный JSON в запросе"})
	}
}

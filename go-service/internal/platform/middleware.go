// middleware.go — общие мидлвари API-сервера.
//
// Воспроизводят поведение Express из core.js/routes/index.js:
//   - security-заголовки на каждом ответе;
//   - recover: паника в хендлере → 500 JSON, а не обрыв соединения
//     (аналог финального error-хендлера routes/index.js);
//   - catch-all /api/ — JSON-404 теми же текстами, что у Node:
//     GET/HEAD → {"error":"Не найдено"}, прочие методы →
//     {"error":"Эндпоинт не найден"} (см. app.get('*') и app.all('/api/*')).
package platform

import (
	"log"
	"net/http"
	"runtime/debug"
)

func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		// Персонализированные ответы (профиль с email, liked-флаги, чаты)
		// не должны кэшироваться промежуточными прокси/CDN.
		h.Set("Cache-Control", "private, no-store")
		next.ServeHTTP(w, r)
	})
}

// statusWriter запоминает, был ли уже отправлен заголовок — аналог
// res.headersSent в Express.
type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (s *statusWriter) WriteHeader(code int) {
	if !s.wrote {
		s.status = code
		s.wrote = true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if !s.wrote {
		s.status = http.StatusOK
		s.wrote = true
	}
	return s.ResponseWriter.Write(b)
}

func Recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("[Unhandled error] %v\n%s", rec, debug.Stack())
				if !sw.wrote {
					WriteJSON(sw, http.StatusInternalServerError, map[string]any{"error": "Внутренняя ошибка сервера"})
				}
			}
		}()
		next.ServeHTTP(sw, r)
	})
}

// APINotFound — универсальный JSON-404 для /api/*, попавших в Go, но не
// имеющих роута (включая несовпадение метода — Express отдавал именно 404,
// а не 405, поэтому и здесь 404).
func APINotFound(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Не найдено"})
	default:
		WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Эндпоинт не найден"})
	}
}

// cors.go — поведение cors() из core.js.
//
// Node: origin-fn пропускает запросы БЕЗ Origin (same-origin/curl) и origin
// === SITE_URL; прочим allow-заголовки не выдаются (браузер сам блокирует).
// Preflight (OPTIONS) cors() отвечает сам — 204 c allow-методами и эхо
// allow-headers. Повторяем это один в один.
package platform

import (
	"net/http"
)

func CORS(siteURL string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			if origin != "" && origin == siteURL {
				h := w.Header()
				h.Set("Access-Control-Allow-Origin", origin)
				h.Add("Vary", "Origin")
				h.Set("Access-Control-Allow-Credentials", "true")
			}
			if r.Method == http.MethodOptions && origin != "" {
				h := w.Header()
				if w.Header().Get("Access-Control-Allow-Origin") != "" {
					h.Set("Access-Control-Allow-Methods", "GET,HEAD,PUT,PATCH,POST,DELETE")
					if rh := r.Header.Get("Access-Control-Request-Headers"); rh != "" {
						h.Set("Access-Control-Allow-Headers", rh)
					}
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
